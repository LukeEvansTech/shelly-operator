package exporterfeed

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

func feedDev(name, addr string, online bool) shellyv1alpha1.ShellyDevice {
	id := "fixture-" + name
	return shellyv1alpha1.ShellyDevice{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: shellyv1alpha1.DeviceLabels("", "", 0),
		},
		Spec: shellyv1alpha1.ShellyDeviceSpec{
			Approval: &shellyv1alpha1.DeviceApproval{DeviceID: id, Address: addr},
		},
		Status: shellyv1alpha1.ShellyDeviceStatus{Address: addr, Online: online, DeviceID: id},
	}
}

func TestRenderConfig(t *testing.T) {
	devs := []shellyv1alpha1.ShellyDevice{
		feedDev("b", "second", true),
		feedDev("a", "first", true),
		feedDev("c", "third", false), // offline: excluded
		feedDev("d", "", true),       // no address: excluded
	}
	got, err := RenderConfig(devs, Options{ListenAddress: ":8080", DeviceUpdateInterval: 30})
	if err != nil {
		t.Fatal(err)
	}
	want := `debug: false
deviceUpdateInterval: 30
devices:
- expectedDeviceID: fixture-a
  host: first
- expectedDeviceID: fixture-b
  host: second
listenAddress: :8080
`
	if got != want {
		t.Errorf("RenderConfig =\n%s\nwant\n%s", got, want)
	}
}

// The poll interval is the single biggest driver of RPC load on the fleet (the
// exporter issues ~6 RPCs per device per cycle), so it is operator-configurable
// rather than fixed. Guard that a non-default value actually reaches the config
// and is not quietly pinned to the old hardcoded 30.
func TestRenderConfigHonoursDeviceUpdateInterval(t *testing.T) {
	devs := []shellyv1alpha1.ShellyDevice{feedDev("a", "10.32.8.10", true)}
	got, err := RenderConfig(devs, Options{ListenAddress: ":8080", DeviceUpdateInterval: 60})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "deviceUpdateInterval: 60") {
		t.Errorf("configured interval must be rendered, got:\n%s", got)
	}
	if strings.Contains(got, "deviceUpdateInterval: 30") {
		t.Errorf("interval must not fall back to the old hardcoded 30:\n%s", got)
	}
}

func TestRenderConfigEmptyFleet(t *testing.T) {
	got, err := RenderConfig(nil, Options{ListenAddress: ":8080", DeviceUpdateInterval: 30})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "devices: []") {
		t.Errorf("empty fleet must render an empty devices list:\n%s", got)
	}
}

func TestRenderConfigDedupesAddresses(t *testing.T) {
	dev := feedDev("a", t.Name(), true)
	got, err := RenderConfig([]shellyv1alpha1.ShellyDevice{dev, dev}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(got, dev.Status.Address) != 1 {
		t.Errorf("duplicate addresses must collapse:\n%s", got)
	}
}

func TestInventoryChanged(t *testing.T) {
	dev := feedDev("a", t.Name(), true)
	pending := dev.DeepCopy()
	pending.Spec.Approval = nil
	changed := dev.DeepCopy()
	changed.Spec.Approval.Address = "other"
	moved := dev.DeepCopy()
	moved.Status.Address = "other"
	replaced := dev.DeepCopy()
	replaced.Status.DeviceID = "other"
	offline := dev.DeepCopy()
	offline.Status.Online = false
	for _, next := range []*shellyv1alpha1.ShellyDevice{pending, changed, moved, replaced, offline} {
		if !inventoryChanged(&dev, next) || !inventoryChanged(next, &dev) {
			t.Errorf("missed inventory transition to or from %+v", next)
		}
	}
	refreshed := dev.DeepCopy()
	now := metav1.Now()
	refreshed.Status.LastSeen = &now
	if inventoryChanged(&dev, refreshed) {
		t.Error("lastSeen alone should not refresh the feed")
	}
}

func TestFeedWaitsForDiscovery(t *testing.T) {
	dev := feedDev("a", t.Name(), true)
	conflict := dev.DeepCopy()
	conflict.Status.Conditions = []metav1.Condition{{
		Type: shellyv1alpha1.ConditionDiscoveryConflict, Status: metav1.ConditionTrue,
	}}
	partial := dev.DeepCopy()
	partial.Labels[shellyv1alpha1.LabelApp] = "next"
	for _, unsettled := range []*shellyv1alpha1.ShellyDevice{conflict, partial} {
		if !inventoryChanged(&dev, unsettled) || !inventoryChanged(unsettled, &dev) {
			t.Fatal("expected discovery and recovery to refresh inventory")
		}
		got, err := RenderConfig([]shellyv1alpha1.ShellyDevice{*unsettled}, Options{})
		if err != nil || !strings.Contains(got, "devices: []") {
			t.Fatalf("expected discovery to settle before listing device, got %q, %v", got, err)
		}
	}
}

func TestInventoryApprovalAndConflictingAddresses(t *testing.T) {
	approved := feedDev("a", t.Name(), true)
	pending := approved.DeepCopy()
	pending.Spec.Approval = nil
	moved := approved.DeepCopy()
	moved.Status.Address = "other"
	changed := approved.DeepCopy()
	changed.Status.DeviceID = "second"
	other := feedDev("b", t.Name(), true)
	for _, devices := range [][]shellyv1alpha1.ShellyDevice{
		{*pending}, {*changed}, {*moved}, {approved, other}, {other, approved, approved}, {approved, *changed},
	} {
		got, err := RenderConfig(devices, Options{})
		if err != nil || !strings.Contains(got, "devices: []") {
			t.Fatalf("expected empty inventory, got %q, %v", got, err)
		}
	}
	other.Status.Online = false
	changed.Spec.Approval.DeviceID = changed.Status.DeviceID
	got, err := RenderConfig([]shellyv1alpha1.ShellyDevice{other, *changed}, Options{})
	if err != nil || !strings.Contains(got, "expectedDeviceID: second") {
		t.Fatal("new approval did not reach the inventory")
	}
}
