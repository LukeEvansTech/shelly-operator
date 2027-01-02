package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/discovery"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

// countingTransport counts every HTTP request the reconciler sends.
type countingTransport struct {
	n     atomic.Int32
	after func(int32)
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	n := c.n.Add(1)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil && c.after != nil {
		c.after(n)
	}
	return resp, err
}

func inSyncReason(dev *shellyv1alpha1.ShellyDevice) string {
	if c := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionInSync); c != nil {
		return c.Reason
	}
	return ""
}

func TestReconcileApprovalGate(t *testing.T) {
	type approval = shellyv1alpha1.DeviceApproval
	cases := []struct {
		name     string
		approval func(id, addr string) *approval
		approved bool
	}{
		{"not approved", func(_, _ string) *approval { return nil }, false},
		{"approved", func(id, addr string) *approval { return &approval{DeviceID: id, Address: addr} }, true},
		{"other id approved", func(id, addr string) *approval { return &approval{DeviceID: id + "0", Address: addr} }, false},
		{"other address approved", func(id, _ string) *approval { return &approval{DeviceID: id, Address: "10.32.8.99"} }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns := newNamespace(t)
			const mac, name = "AABBCCDDEEA0", "aabbccddeea0"
			fake := &shellytest.Device{ID: "appr1", MAC: mac, Gen: 2, InitialConfig: map[string]map[string]any{
				"sys": {"device": map[string]any{"eco_mode": false}},
			}}
			srv := shellytest.New(fake)
			defer srv.Close()
			dev := createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
			dev.Spec.Approval = tc.approval(dev.Status.DeviceID, dev.Status.Address)
			if err := k8sClient.Update(context.Background(), dev); err != nil {
				t.Fatal(err)
			}
			// A registry entry is not an approval.
			createRegistryCM(t, ns, map[string]string{name: `{"room":"lounge"}`})
			createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
				System: &shellyv1alpha1.SystemSection{EcoMode: new(true)},
			})

			sent := &countingTransport{}
			r := newRegistryReconciler()
			r.HTTP = &http.Client{Transport: sent}
			got := reconcile(t, r, ns, name)

			wantReason, wantRoom := shellyv1alpha1.ReasonPendingApproval, ""
			if tc.approved {
				wantReason, wantRoom = shellyv1alpha1.ReasonInSync, "lounge"
			}
			if reason := inSyncReason(got); reason != wantReason {
				t.Errorf("InSync reason = %q, want %q", reason, wantReason)
			}
			if room := got.Labels[shellyv1alpha1.LabelRoom]; room != wantRoom {
				t.Errorf("room label = %q, want %q", room, wantRoom)
			}
			if tc.approved != (sent.n.Load() > 0) {
				t.Errorf("sent %d requests, approved = %v", sent.n.Load(), tc.approved)
			}
			if eco := fake.ConfigSnapshot()["sys"]["device"].(map[string]any)["eco_mode"]; eco != tc.approved {
				t.Errorf("device eco_mode = %v, want %v", eco, tc.approved)
			}
		})
	}
}

// The gate comes before the Secrets are read: an unapproved device whose
// profile names a missing Secret reports the approval, not the Secret.
func TestPendingApprovalReadsNoSecret(t *testing.T) {
	ns := newNamespace(t)
	dev := createDevice(t, ns, "AABBCCDDEEA1", "127.0.0.1:1", true, false, "")
	dev.Spec.Approval = nil
	if err := k8sClient.Update(context.Background(), dev); err != nil {
		t.Fatal(err)
	}
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "absent", Key: "value"},
		},
	})

	r, _ := newReconciler()
	if got := inSyncReason(reconcile(t, r, ns, "aabbccddeea1")); got != shellyv1alpha1.ReasonPendingApproval {
		t.Errorf("InSync reason = %q, want %q", got, shellyv1alpha1.ReasonPendingApproval)
	}
}

// An approval holds for one id and one address. When discovery records
// another value the device waits again, until the user approves that value.
func TestApprovalEndsWhenIdentityChanges(t *testing.T) {
	cases := []struct {
		name   string
		change func(st *shellyv1alpha1.ShellyDeviceStatus, newAddr string)
	}{
		{"id", func(st *shellyv1alpha1.ShellyDeviceStatus, _ string) { st.DeviceID = "appr2-new" }},
		{"address", func(st *shellyv1alpha1.ShellyDeviceStatus, newAddr string) { st.Address = newAddr }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			ns := newNamespace(t)
			const mac, name = "AABBCCDDEEA2", "aabbccddeea2"
			fake := &shellytest.Device{ID: "appr2", MAC: mac, Gen: 2}
			srv := shellytest.New(fake)
			defer srv.Close()
			moved := shellytest.New(&shellytest.Device{ID: "appr2", MAC: mac, Gen: 2})
			defer moved.Close()
			createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
			createProfile(t, ns, shellyv1alpha1.ProfileConfig{})

			sent := &countingTransport{}
			r, _ := newReconciler()
			r.HTTP = &http.Client{Transport: sent}
			dev := reconcile(t, r, ns, name)
			if got := inSyncReason(dev); got != shellyv1alpha1.ReasonInSync {
				t.Fatalf("InSync reason = %q, want %q", got, shellyv1alpha1.ReasonInSync)
			}

			tc.change(&dev.Status, hostOf(moved.URL))
			if err := k8sClient.Status().Update(ctx, dev); err != nil {
				t.Fatal(err)
			}
			before := sent.n.Load()
			dev = reconcile(t, r, ns, name)
			if got := inSyncReason(dev); got != shellyv1alpha1.ReasonPendingApproval {
				t.Errorf("InSync reason = %q, want %q", got, shellyv1alpha1.ReasonPendingApproval)
			}
			if got := sent.n.Load(); got != before {
				t.Errorf("sent %d requests to a device awaiting approval", got-before)
			}

			if tc.name == "id" {
				// The new approval also has to match the live fixture.
				replacement := shellytest.New(&shellytest.Device{ID: dev.Status.DeviceID, MAC: mac, Gen: 2})
				defer replacement.Close()
				dev.Status.Address = hostOf(replacement.URL)
				if err := k8sClient.Status().Update(ctx, dev); err != nil {
					t.Fatal(err)
				}
			}
			dev.Spec.Approval = &shellyv1alpha1.DeviceApproval{
				DeviceID: dev.Status.DeviceID, Address: dev.Status.Address,
			}
			if err := k8sClient.Update(ctx, dev); err != nil {
				t.Fatal(err)
			}
			if got := inSyncReason(reconcile(t, r, ns, name)); got != shellyv1alpha1.ReasonInSync {
				t.Errorf("InSync reason after new approval = %q, want %q", got, shellyv1alpha1.ReasonInSync)
			}
		})
	}
}

// movingClient records a new status.address right after the reconcile has
// read the device, as a discovery sweep can.
type movingClient struct {
	client.Client
	address string
}

func (c movingClient) Get(
	ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	dev, ok := obj.(*shellyv1alpha1.ShellyDevice)
	if !ok || dev.Status.Address == c.address {
		return nil
	}
	moved := dev.DeepCopy()
	moved.Status.Address = c.address
	return c.Client.Status().Update(ctx, moved)
}

// Keeping the original address is insufficient. Once discovery records
// a move, neither endpoint belongs to this cycle.
func TestReconcileStopsOnRecordedMove(t *testing.T) {
	ns := newNamespace(t)
	const mac, name = "AABBCCDDEEA3", "aabbccddeea3"
	fake := &shellytest.Device{ID: "appr3", MAC: mac, Gen: 2, InitialConfig: map[string]map[string]any{
		"sys": {"device": map[string]any{"eco_mode": false}},
	}}
	srv := shellytest.New(fake)
	defer srv.Close()
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()

	createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
	createPasswordSecret(t, ns, strings.Repeat("x", 12))
	// The registry stamp conflicts with the discovery update.
	createRegistryCM(t, ns, map[string]string{name: `{"room":"lounge"}`})
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		System: &shellyv1alpha1.SystemSection{EcoMode: new(true)},
		Auth: &shellyv1alpha1.AuthSection{
			Enable:            new(true),
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "device-admin", Key: "password"},
		},
	})

	r := newRegistryReconciler()
	r.Client = movingClient{Client: k8sClient, address: hostOf(other.URL)}
	sent := &countingTransport{}
	r.HTTP = &http.Client{Transport: sent}
	got := reconcile(t, r, ns, name)

	if sent.n.Load() != 0 || fake.AuthEnabled() {
		t.Error("sent a request after the device moved")
	}
	if got.Status.Address != hostOf(other.URL) || got.Labels[shellyv1alpha1.LabelRoom] != "" || inSyncReason(got) != "" {
		t.Error("expected the discovery update alone")
	}
}

func TestMoveWithoutRegistryPatch(t *testing.T) {
	ns := newNamespace(t)
	fake := &shellytest.Device{ID: "fixture", MAC: "fixture", Gen: 2}
	srv := shellytest.New(fake)
	defer srv.Close()
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	dev := createDevice(t, ns, fake.MAC, hostOf(srv.URL), true, false, "")
	createProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	r, _ := newReconciler()
	r.Client = movingClient{Client: k8sClient, address: hostOf(other.URL)}
	sent := &countingTransport{}
	r.HTTP = &http.Client{Transport: sent}
	got := reconcile(t, r, ns, dev.Name)
	if sent.n.Load() != 0 || got.Status.Address != hostOf(other.URL) || inSyncReason(got) != "" {
		t.Error("expected the cycle to stop before the first probe or status write")
	}
}

func TestReconcileStopsAfterRecordedMoveAndReturn(t *testing.T) {
	ctx := t.Context()
	ns := newNamespace(t)
	const mac = "AABBCCDDEEA6"
	fixture := func() *shellytest.Device {
		return &shellytest.Device{ID: "fixture", MAC: mac, Gen: 2, Model: "SNPL-00112UK", App: "PlusPlugUK"}
	}
	first, other := shellytest.New(fixture()), shellytest.New(fixture())
	defer first.Close()
	defer other.Close()
	start := createDevice(t, ns, mac, hostOf(first.URL), true, false, "")
	createProfile(t, ns, shellyv1alpha1.ProfileConfig{})

	sweep := func(addr string) {
		t.Helper()
		s := &discovery.Sweeper{Client: k8sClient, Namespace: ns, ExtraHosts: []string{addr}}
		if err := s.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var observed shellyv1alpha1.ShellyDevice
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(start), &observed); err != nil {
			t.Fatal(err)
		}
		if observed.Status.Address != addr || observed.Generation != start.Generation {
			t.Fatalf("expected discovery to record %s without changing the spec", addr)
		}
	}
	sent := &countingTransport{after: func(n int32) {
		if n == 1 {
			sweep(hostOf(other.URL))
			sweep(hostOf(first.URL))
		}
	}}
	r, _ := newReconciler()
	r.HTTP = &http.Client{Transport: sent}
	got := reconcile(t, r, ns, start.Name)
	if sent.n.Load() != 1 || inSyncReason(got) != "" {
		t.Fatal("expected the old cycle to stop after the probe")
	}
	attempt := &shellyv1alpha1.FirmwareUpdateAttempt{Time: metav1.Now(), Target: "next"}
	if r.recordUpdateAttempt(ctx, start, attempt) || r.saveAuthChange(ctx, start, true) == nil {
		t.Fatal("accepted a result from before the move")
	}

	// A routine observation of the same pair keeps the revision, and
	// the original approval still permits a fresh cycle.
	sweep(hostOf(first.URL))
	fresh := reconcile(t, r, ns, start.Name)
	if !sameApproval(got, fresh) || inSyncReason(fresh) != shellyv1alpha1.ReasonInSync {
		t.Fatal("expected a fresh cycle to finish under the original approval")
	}
}

func TestApprovalWithdrawnDuringRequest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after int32
		calls int
	}{
		{"identity probe", 1, 0},
		{"auth challenge", 2, 0},
		{"system status", 6, 2}, // probe and POST for the challenge, config and status
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := newNamespace(t)
			fake := &shellytest.Device{ID: "fixture", MAC: "fixture", Gen: 2, Password: strings.Repeat("p", 12), RestartRequired: true}
			srv := shellytest.New(fake)
			defer srv.Close()
			dev := createDevice(t, ns, fake.MAC, hostOf(srv.URL), true, false, "")
			createRegistryCM(t, ns, map[string]string{dev.Name: `{"room":"lounge"}`})
			createPasswordSecret(t, ns, fake.Password)
			createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
				Auth: &shellyv1alpha1.AuthSection{
					Enable:            new(false),
					PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "device-admin", Key: "password"},
				},
			})
			sent := &countingTransport{after: func(n int32) {
				if n == tc.after {
					if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(dev), dev); err != nil {
						t.Fatal(err)
					}
					dev.Spec.Approval = nil
					if err := k8sClient.Update(t.Context(), dev); err != nil {
						t.Fatal(err)
					}
				}
			}}
			r := newRegistryReconciler()
			r.HTTP = &http.Client{Transport: sent}
			got := reconcile(t, r, ns, dev.Name)
			if got.Spec.Approval != nil || sent.n.Load() != tc.after || len(fake.RecordedCalls()) != tc.calls {
				t.Fatalf("expected to stop after request %d, sent %d", tc.after, sent.n.Load())
			}
			if got.ResourceVersion != dev.ResourceVersion || got.Status.RestartRequired || len(r.clients) != 0 {
				t.Error("expected no further writes or cached session")
			}
		})
	}
}

func TestStatusRetriesRespectReapproval(t *testing.T) {
	ctx := t.Context()
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	start := createDevice(t, newNamespace(t), "fixture", hostOf(srv.URL), true, false, "")
	current := start.DeepCopy()
	current.Spec.Approval = nil
	if err := k8sClient.Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	// Even approval of the same pair starts a new generation.
	current.Spec.Approval = start.Spec.Approval
	if err := k8sClient.Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	r, _ := newReconciler()
	attempt := &shellyv1alpha1.FirmwareUpdateAttempt{Time: metav1.Now(), Target: "next"}
	if r.recordUpdateAttempt(ctx, start, attempt) {
		t.Error("recorded a firmware attempt from an earlier approval")
	}
	if err := r.saveAuthChange(ctx, start, true); err == nil {
		t.Error("recorded an auth change from an earlier approval")
	}
	var got shellyv1alpha1.ShellyDevice
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(start), &got); err != nil {
		t.Fatal(err)
	}
	if got.ResourceVersion != current.ResourceVersion {
		t.Error("status changed after reapproval")
	}

	// A concurrent observation under the same approval still permits a retry.
	current.Status.DeviceName = "updated"
	if err := k8sClient.Status().Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	if !r.recordUpdateAttempt(ctx, &got, attempt) || got.Status.DeviceName != current.Status.DeviceName || got.Status.LastFirmwareUpdate == nil {
		t.Error("expected the retry to retain the observation and refresh the working copy")
	}
}

// Discovery gives a replacement its own object, so the approved object still
// matches its approval until it goes stale. The device that took the address
// must get neither the password nor any configuration.
func TestReplacementAtApprovedAddressGetsNothing(t *testing.T) {
	ns := newNamespace(t)
	const mac, name = "AABBCCDDEEA4", "aabbccddeea4"
	other := &shellytest.Device{ID: "appr5", MAC: "AABBCCDDEEA5", Gen: 2, InitialConfig: map[string]map[string]any{
		"sys": {"device": map[string]any{"eco_mode": false}},
	}}
	srv := shellytest.New(other)
	defer srv.Close()
	createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
	createPasswordSecret(t, ns, strings.Repeat("x", 12))
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		System: &shellyv1alpha1.SystemSection{EcoMode: new(true)},
		Auth: &shellyv1alpha1.AuthSection{
			Enable:            new(true),
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "device-admin", Key: "password"},
		},
	})

	r, _ := newReconciler()
	if got := inSyncReason(reconcile(t, r, ns, name)); got != shellyv1alpha1.ReasonPendingApproval {
		t.Errorf("InSync reason = %q, want %q", got, shellyv1alpha1.ReasonPendingApproval)
	}
	if calls := other.RecordedCalls(); len(calls) != 0 {
		t.Errorf("the replacement got %d calls (first: %s), want 0", len(calls), calls[0].Method)
	}
	if other.AuthEnabled() {
		t.Error("the replacement got the profile's password")
	}
}

// An upgrade can approve devices ahead of the operator that records their ID.
// The first sweep then completes the match without another step.
func TestApprovalSetBeforeTheIDIsRecorded(t *testing.T) {
	ctx := t.Context()
	ns := newNamespace(t)
	const mac = "AABBCCDDEEA7"
	srv := shellytest.New(&shellytest.Device{ID: "fixture", MAC: mac, Gen: 2, Model: "SNPL-00112UK", App: "PlusPlugUK"})
	defer srv.Close()
	addr := hostOf(srv.URL)
	dev := createDevice(t, ns, mac, addr, true, false, "")
	createProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	dev.Spec.Approval = &shellyv1alpha1.DeviceApproval{DeviceID: "fixture", Address: addr}
	if err := k8sClient.Update(ctx, dev); err != nil {
		t.Fatal(err)
	}
	dev.Status.DeviceID = "" // as an operator without this field leaves it
	if err := k8sClient.Status().Update(ctx, dev); err != nil {
		t.Fatal(err)
	}

	r, _ := newReconciler()
	if got := reconcile(t, r, ns, dev.Name); inSyncReason(got) != shellyv1alpha1.ReasonPendingApproval {
		t.Fatalf("before the sweep: reason = %q, want %q", inSyncReason(got), shellyv1alpha1.ReasonPendingApproval)
	}
	s := &discovery.Sweeper{Client: k8sClient, Namespace: ns, ExtraHosts: []string{addr}}
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := reconcile(t, r, ns, dev.Name); inSyncReason(got) != shellyv1alpha1.ReasonInSync {
		t.Errorf("after the sweep: reason = %q, want %q", inSyncReason(got), shellyv1alpha1.ReasonInSync)
	}
}
