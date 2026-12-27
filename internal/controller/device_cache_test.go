package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/discovery"
	"github.com/LukeEvansTech/shelly-operator/internal/drift"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestClientLifetime(t *testing.T) {
	r, _ := newReconciler()
	srv := httptest.NewServer(http.NotFoundHandler())
	key := deviceKey{object: client.ObjectKey{Name: "unit"}, uid: "one", addr: hostOf(srv.URL)}
	srv.Close()
	first := r.deviceClient(key, "device", "")
	if first != r.deviceClient(key, "device", "") || first == r.deviceClient(key, "device", strings.Repeat("p", 8)) {
		t.Fatal("reuse and rotation should differ")
	}
	other := key
	other.uid = "two"
	if r.deviceClient(other, "device", "") == r.deviceClient(key, "device", "") {
		t.Fatal("distinct UIDs shared a session")
	}
	r.pruneClients(key.object, &other)
	if len(r.clients) != 1 || r.clients[key] != nil {
		t.Fatal("old UID retained")
	}
	c := r.deviceClient(other, "device", "")
	if _, err := c.GetConfig(t.Context()); err == nil {
		t.Fatal("expected transport error")
	}
	r.retireInvalid(t.Context(), &shellyv1alpha1.ShellyDevice{}, c)
	if len(r.clients) != 0 {
		t.Fatal("failed client retained")
	}
	r.deviceClient(key, "device", "")
	other.addr = ""
	r.pruneClients(key.object, &other)
	if len(r.clients) != 0 {
		t.Fatal("moved device retained")
	}
	r.deviceClient(other, "device", "")
	r.pruneClients(key.object, nil)
	if len(r.clients) != 0 {
		t.Fatal("absent device retained")
	}
}

func TestChangedDeviceOnlyMarksMatchingAddressOffline(t *testing.T) {
	for _, moved := range []bool{false, true} {
		ns := newNamespace(t)
		name := strings.Repeat("a", 12)
		fake := &shellytest.Device{ID: "expected", MAC: "different", Gen: 2}
		srv := shellytest.New(fake)
		defer srv.Close()
		dev := createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
		createProfile(t, ns, shellyv1alpha1.ProfileConfig{})
		r, _ := newReconciler()
		if moved {
			other := shellytest.New(&shellytest.Device{ID: fake.ID, MAC: name, Gen: 2})
			defer other.Close()
			r.Client = movingClient{Client: k8sClient, address: hostOf(other.URL)}
		}
		got := reconcile(t, r, ns, dev.Name)
		if got.Status.Online != moved || len(r.clients) != 0 || len(fake.RecordedCalls()) != 0 {
			t.Error("unexpected session, call or offline transition")
		}
	}
}

func TestWifiAttemptEvictsBeforeRecheck(t *testing.T) {
	for _, failed := range []bool{false, true} {
		var writes atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodGet {
				if writes.Load() == 0 {
					_, _ = w.Write([]byte(`{"mac":"unit","id":"unit"}`))
				} else {
					_, _ = w.Write([]byte(`{"mac":"changed","id":"unit"}`))
				}
				return
			}
			writes.Add(1)
			if failed {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"result":{}}`))
		}))
		defer srv.Close()
		r, _ := newReconciler()
		dev := createDevice(t, newNamespace(t), "unit", hostOf(srv.URL), true, false, "")
		key := deviceKey{object: client.ObjectKeyFromObject(dev), uid: dev.UID, addr: dev.Status.Address}
		c := r.deviceClient(key, dev.Spec.Approval.DeviceID, "")
		profile := &shellyv1alpha1.ShellyProfile{}
		findings := []drift.Finding{{Section: sectionWifi}}
		_, _, err := r.enforceAndRecheck(t.Context(), c, dev, profile,
			nil, "", "", fleet.WifiPasswords{}, findings, false)
		if err == nil || len(r.clients) != 0 || writes.Load() != 1 || c.IdentityChanged() == failed {
			t.Error("expected eviction and no recheck call to a changed identity")
		}
	}
}

func TestEnrollmentSurvivesRediscoveryAndRestart(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("b", 12)
	device := func() *shellytest.Device {
		return &shellytest.Device{ID: name, MAC: name, Gen: 2, Model: "SNPL-00112UK", App: "PlusPlugUK",
			InitialConfig: map[string]map[string]any{"wifi": {"sta": map[string]any{"ssid": "old"}}}}
	}
	first, replacement := device(), device()
	original, other := shellytest.New(first), shellytest.New(replacement)
	defer original.Close()
	defer other.Close()
	var replaced atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if replaced.Load() {
			other.Config.Handler.ServeHTTP(w, req)
			return
		}
		original.Config.Handler.ServeHTTP(w, req)
	}))
	defer srv.Close()
	addr := hostOf(srv.URL)
	dev := createDevice(t, ns, name, addr, true, false, "")
	createPasswordSecret(t, ns, strings.Repeat("p", 8))
	createWifiSecret(t, ns)
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			Enable:            new(true),
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "device-admin", Key: "password"},
		},
		Wifi: &shellyv1alpha1.WifiSection{
			Sta: &shellyv1alpha1.WifiNetwork{
				SSID:          "new",
				PassSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "wifi-creds", Key: "new"},
			},
		},
	})

	r, _ := newReconciler()
	got := reconcile(t, r, ns, name)
	if !got.Status.AuthEnabled || !first.AuthEnabled() || len(r.clients) != 0 ||
		!meta.IsStatusConditionTrue(got.Status.Conditions, shellyv1alpha1.ConditionAuthRequired) {
		t.Fatal("expected persisted enrollment and eviction on Wi-Fi apply")
	}
	// One challenge before the Wi-Fi write and a fresh one for the
	// recheck, even though the endpoint and credentials still match.
	if first.Challenges() != 2 || inSyncReason(got) != shellyv1alpha1.ReasonInSync {
		t.Fatalf("expected a fresh challenge after Wi-Fi, got %d (%s)", first.Challenges(), inSyncReason(got))
	}

	replaced.Store(true)
	s := &discovery.Sweeper{Client: k8sClient, Namespace: ns, ExtraHosts: []string{addr}}
	if err := s.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	restarted, _ := newReconciler()
	for _, next := range []*ShellyDeviceReconciler{r, restarted} {
		got = reconcile(t, next, ns, name)
		if got.UID != dev.UID || got.Status.AuthEnabled || !shellyv1alpha1.AuthRequired(&got.Status) ||
			inSyncReason(got) != shellyv1alpha1.ReasonAuthRequired {
			t.Fatal("rediscovery lost the authentication requirement")
		}
	}
	for _, call := range replacement.RecordedCalls() {
		if call.Method != "Shelly.GetConfig" {
			t.Fatalf("unexpected call after rediscovery: %s", call.Method)
		}
	}
}

func TestRediscoveryWithCachedChallenge(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("d", 12)
	pw := strings.Repeat("p", 8)
	device := func(password string) *shellytest.Device {
		return &shellytest.Device{ID: name, MAC: name, Gen: 2, Model: "SNPL-00112UK", App: "PlusPlugUK", Password: password}
	}
	first, second := device(pw), device("")
	original, other := shellytest.New(first), shellytest.New(second)
	defer original.Close()
	defer other.Close()
	var changed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if changed.Load() {
			other.Config.Handler.ServeHTTP(w, req)
			return
		}
		original.Config.Handler.ServeHTTP(w, req)
	}))
	defer srv.Close()
	addr := hostOf(srv.URL)
	createDevice(t, ns, name, addr, true, false, "")
	createPasswordSecret(t, ns, pw)
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			Enable:            new(true),
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "device-admin", Key: "password"},
		},
	})
	r, _ := newReconciler()
	s := &discovery.Sweeper{Client: k8sClient, Namespace: ns, ExtraHosts: []string{addr}}
	if err := s.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := reconcile(t, r, ns, name)
	if inSyncReason(got) != shellyv1alpha1.ReasonInSync || len(r.clients) != 1 || first.Challenges() != 1 {
		t.Fatal("expected a cached session")
	}
	changed.Store(true)
	if err := s.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	got = reconcile(t, r, ns, name)
	if got.Status.AuthEnabled || !shellyv1alpha1.AuthRequired(&got.Status) || inSyncReason(got) != shellyv1alpha1.ReasonAuthRequired {
		t.Fatal("expected the new observation to require a fresh challenge")
	}
	if calls := second.RecordedCalls(); len(calls) != 1 || calls[0].Method != "Shelly.GetConfig" {
		t.Fatal("expected only a config read")
	}
}

// Commit a concurrent discovery update between the confirmed RPC and
// the first status write, forcing an actual resourceVersion conflict.
type disableConflictClient struct {
	client.Client
	moved    bool
	injected bool
}

func (c *disableConflictClient) Status() client.SubResourceWriter {
	return disableConflictWriter{SubResourceWriter: c.Client.Status(), source: c}
}

type disableConflictWriter struct {
	client.SubResourceWriter
	source *disableConflictClient
}

func (w disableConflictWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if !w.source.injected {
		w.source.injected = true
		var current shellyv1alpha1.ShellyDevice
		if err := w.source.Get(ctx, client.ObjectKeyFromObject(obj), &current); err != nil {
			return err
		}
		current.Status.Firmware = "newer"
		if w.source.moved {
			current.Status.DeviceID = "different"
		}
		if err := w.SubResourceWriter.Update(ctx, &current); err != nil {
			return err
		}
	}
	return w.SubResourceWriter.Update(ctx, obj, opts...)
}

func TestDisableStatusConflict(t *testing.T) {
	for _, moved := range []bool{false, true} {
		ctx := t.Context()
		name, pw := strings.Repeat("d", 12), strings.Repeat("p", 8)
		fake := &shellytest.Device{ID: name, MAC: name, Gen: 2, Password: pw}
		srv := shellytest.New(fake)
		defer srv.Close()
		addr := hostOf(srv.URL)
		dev := createDevice(t, newNamespace(t), name, addr, true, false, "")
		dev.Status.AuthEnabled = true
		shellyv1alpha1.RememberAuth(dev)
		if err := k8sClient.Status().Update(ctx, dev); err != nil {
			t.Fatal(err)
		}
		r, _ := newReconciler()
		writer := &disableConflictClient{Client: k8sClient, moved: moved}
		r.Client = writer
		c := shelly.NewDeviceClient(addr, name, name, pw, srv.Client())
		err := r.applyAuth(ctx, c, dev, false, pw)
		if (err != nil) != moved || !writer.injected || fake.AuthEnabled() {
			t.Fatalf("unexpected disable outcome after conflict, moved=%v: %v", moved, err)
		}
		calls := fake.RecordedCalls()
		if len(calls) != 2 || calls[0].Method != "Shelly.GetConfig" || calls[1].Method != "Shelly.SetAuth" {
			t.Fatal("expected one challenged read and one auth change")
		}
		var got shellyv1alpha1.ShellyDevice
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(dev), &got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Firmware != "newer" || got.Status.AuthEnabled != moved || shellyv1alpha1.AuthRequired(&got.Status) != moved {
			t.Fatal("expected to preserve concurrent status and clear only the matching device")
		}
		if !moved && !meta.IsStatusConditionFalse(got.Status.Conditions, shellyv1alpha1.ConditionAuthRequired) {
			t.Fatal("missing confirmed disable transition")
		}
	}
}
