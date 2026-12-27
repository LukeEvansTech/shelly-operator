package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

// checkRefusedAnswer reconciles the device and fails the test unless the
// condition names the limit and the device got no write.
func checkRefusedAnswer(t *testing.T, ns, name string, fake *shellytest.Device, wantMsg string) {
	t.Helper()
	r, _ := newReconciler()
	dev := reconcile(t, r, ns, name)

	cond := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionInSync)
	if cond == nil || cond.Status != metav1.ConditionUnknown || cond.Reason != shellyv1alpha1.ReasonConfigFetchFailed {
		t.Fatalf("condition = %+v, want Unknown/ConfigFetchFailed", cond)
	}
	if !strings.Contains(cond.Message, wantMsg) {
		t.Errorf("message = %q, want it to contain %q", cond.Message, wantMsg)
	}
	calls := fake.RecordedCalls()
	if n := countScheduleWrites(calls); n != 0 {
		t.Errorf("schedule writes = %d, want none", n)
	}
	for _, c := range calls {
		if strings.HasSuffix(c.Method, ".SetConfig") {
			t.Errorf("unexpected %s", c.Method)
		}
	}
}

func TestReconcileReportsTooManyScheduleJobs(t *testing.T) {
	ns := newNamespace(t)
	jobs := make([]map[string]any, 0, 65)
	for range 65 {
		jobs = append(jobs, deviceSwitchOnJob("0 0 22 * * *"))
	}
	fake := &shellytest.Device{ID: "devlim1", MAC: "AABBCCDDEEB0", Gen: 2,
		InitialConfig:    map[string]map[string]any{"sys": {"device": map[string]any{}}},
		InitialSchedules: jobs,
	}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDevice(t, ns, "AABBCCDDEEB0", hostOf(srv.URL), true, false, "")
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{Schedules: &shellyv1alpha1.ScheduleSection{}})

	checkRefusedAnswer(t, ns, "aabbccddeeb0", fake, "65 schedule jobs, more than the limit of 64")
}

func TestReconcileReportsTooManySwitches(t *testing.T) {
	ns := newNamespace(t)
	cfg := map[string]map[string]any{"sys": {"device": map[string]any{}}}
	for i := range 17 {
		cfg[fmt.Sprintf("switch:%d", i)] = map[string]any{"auto_off": false}
	}
	fake := &shellytest.Device{ID: "devlim2", MAC: "AABBCCDDEEB1", Gen: 2, InitialConfig: cfg}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDevice(t, ns, "AABBCCDDEEB1", hostOf(srv.URL), true, false, "")
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Switch: &shellyv1alpha1.SwitchSection{AutoOff: new(true)},
	})

	checkRefusedAnswer(t, ns, "aabbccddeeb1", fake, "17 switch components, more than the limit of 16")
}

type wifiApprovalReader struct {
	client.Reader
	device *shellytest.Device
}

func (r wifiApprovalReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*shellyv1alpha1.ShellyDevice); ok {
		calls := r.device.RecordedCalls()
		if len(calls) > 0 && calls[len(calls)-1].Method == rpcWifiSetConfig {
			return &url.Error{Op: "Get", URL: "https://api.invalid", Err: errors.New("API read failed")}
		}
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func TestWifiRecheckReportsApprovalReadFailure(t *testing.T) {
	ns := newNamespace(t)
	fake := &shellytest.Device{ID: "fixture", MAC: "fixture", Gen: 2, InitialConfig: map[string]map[string]any{
		"wifi": {"sta": map[string]any{"enable": true, "ssid": "before"}},
	}}
	srv := shellytest.New(fake)
	defer srv.Close()
	dev := createDevice(t, ns, fake.MAC, hostOf(srv.URL), true, false, "")
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Wifi: &shellyv1alpha1.WifiSection{
			Sta: &shellyv1alpha1.WifiNetwork{Enable: new(true), SSID: "after"},
		},
	})
	r, _ := newReconciler()
	r.Reader = wifiApprovalReader{Reader: r.Reader, device: fake}
	got := reconcile(t, r, ns, dev.Name)
	cond := meta.FindStatusCondition(got.Status.Conditions, shellyv1alpha1.ConditionInSync)
	if cond == nil || cond.Status != metav1.ConditionUnknown || cond.Reason != shellyv1alpha1.ReasonConfigFetchFailed ||
		!strings.Contains(cond.Message, "API read failed") {
		t.Fatalf("expected the API read failure after Wi-Fi apply, got %+v", cond)
	}
}

func TestWifiRecheckReportsSwitchLimit(t *testing.T) {
	ns := newNamespace(t)
	cfg := make(map[string]map[string]any)
	for i := range 17 {
		cfg[fmt.Sprintf("switch:%d", i)] = map[string]any{}
	}
	fake := &shellytest.Device{ID: "fixture", MAC: "fixture", Gen: 2, RecheckConfig: cfg,
		InitialConfig: map[string]map[string]any{
			"wifi": {"sta": map[string]any{"enable": true, "ssid": "before"}},
		},
	}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDevice(t, ns, fake.MAC, hostOf(srv.URL), true, false, "")
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Wifi: &shellyv1alpha1.WifiSection{
			Sta: &shellyv1alpha1.WifiNetwork{Enable: new(true), SSID: "after"},
		},
	})
	r, _ := newReconciler()
	dev := reconcile(t, r, ns, fake.MAC)
	if fake.ConfigSnapshot()["wifi"]["sta"].(map[string]any)["ssid"] != "after" {
		t.Fatal("expected WiFi to be applied before verification")
	}
	cond := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionInSync)
	if cond == nil || cond.Status != metav1.ConditionUnknown || cond.Reason != shellyv1alpha1.ReasonConfigFetchFailed ||
		!strings.Contains(cond.Message, "17 switch components, more than the limit of 16") {
		t.Errorf("expected the verification limit, got %+v", cond)
	}
}

// The reconcile deadline works through the context: a run of device writes
// has to stop at the first call that the deadline cuts off.
func TestApplyFirmwareStopsAtDeadline(t *testing.T) {
	var deletes atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var rpc struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(req.Body).Decode(&rpc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if rpc.Method == rpcScheduleDelete {
			deletes.Add(1)
			<-release // no answer while the test runs
			return
		}
		const job = `{"id":%d,"enable":true,"timespec":"@daily","calls":[{"method":"Shelly.Update"}]}`
		_, _ = fmt.Fprintf(w, `{"id":1,"result":{"jobs":[`+job+`,`+job+`]}}`, 1, 2)
	}))
	defer srv.Close()
	defer close(release) // runs before srv.Close, which waits for the handler

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := applyFirmware(ctx, shelly.NewClient(hostOf(srv.URL)), false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context deadline", err)
	}
	if n := deletes.Load(); n != 1 {
		t.Errorf("Schedule.Delete requests = %d, want 1", n)
	}
}

type deadlineTransport struct {
	http.RoundTripper
	deadline time.Time
}

func (d *deadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && req.URL.Path == "/rpc" {
		d.deadline, _ = req.Context().Deadline()
		_ = req.Body.Close()
		return nil, errors.New("stop after observing RPC context")
	}
	return d.RoundTripper.RoundTrip(req)
}

func TestDeviceControllerDeadlineReachesRPC(t *testing.T) {
	ns := newNamespace(t)
	srv := shellytest.New(&shellytest.Device{ID: "fixture", MAC: "fixture", Gen: 2})
	defer srv.Close()
	dev := createDevice(t, ns, "fixture", hostOf(srv.URL), true, false, "")
	createProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	r, _ := newReconciler()
	transport := &deadlineTransport{RoundTripper: srv.Client().Transport}
	r.HTTP = &http.Client{Transport: transport} // no independent HTTP timeout
	opts := deviceControllerOptions()
	opts.Reconciler = r
	opts.SkipNameValidation = new(true)
	controller, err := ctrlcontroller.NewUnmanaged("device-deadline", opts)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = controller.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(dev)})
	if err != nil {
		t.Fatal(err)
	}
	if reconcileTimeout <= 0 || transport.deadline.Before(start.Add(reconcileTimeout)) ||
		transport.deadline.After(time.Now().Add(reconcileTimeout)) {
		t.Errorf("request deadline = %v, want controller timeout of %v", transport.deadline, reconcileTimeout)
	}
}
