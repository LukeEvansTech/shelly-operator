/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package metrics_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/metrics"
)

const testNamespace = "shelly-devices"

// newScheme builds a scheme with the shelly types registered.
func newScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = shellyv1alpha1.AddToScheme(s)
	return s
}

// makeDevice creates a ShellyDevice with the given status for use in tests.
func makeDevice(name, mac, deviceName string, online bool, inSyncStatus metav1.ConditionStatus, availFW string) *shellyv1alpha1.ShellyDevice {
	dev := &shellyv1alpha1.ShellyDevice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: testNamespace,
		},
		Status: shellyv1alpha1.ShellyDeviceStatus{
			MAC:               mac,
			DeviceName:        deviceName,
			Online:            online,
			AvailableFirmware: availFW,
		},
	}
	if inSyncStatus != "" {
		dev.Status.Conditions = []metav1.Condition{
			{
				Type:               shellyv1alpha1.ConditionInSync,
				Status:             inSyncStatus,
				Reason:             "Test",
				LastTransitionTime: metav1.Now(),
			},
		}
	}
	return dev
}

// TestDeviceCollector_Online verifies shelly_device_online gauge values.
func TestDeviceCollector_Online(t *testing.T) {
	onlineDev := makeDevice("aabbcc001100", "AABBCC001100", "living-room", true, metav1.ConditionTrue, "")
	offlineDev := makeDevice("aabbcc001101", "AABBCC001101", "kitchen", false, metav1.ConditionFalse, "")

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(onlineDev, offlineDev).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	reg := prometheus.NewPedanticRegistry()
	if err := reg.Register(col); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Expect exactly 2 samples: one per device.
	count := testutil.CollectAndCount(col, "shelly_device_online")
	if count != 2 {
		t.Errorf("shelly_device_online: want 2 samples, got %d", count)
	}

	// Verify exact values via text comparison.
	expected := `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="",mac="AABBCC001100",name="living-room",room=""} 1
shelly_device_online{appliance="",mac="AABBCC001101",name="kitchen",room=""} 0
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
		t.Errorf("shelly_device_online mismatch:\n%v", err)
	}
}

// TestDeviceCollector_InSync verifies shelly_device_in_sync:
// True -> 1, False -> 0, Unknown -> 0, absent -> 0.
func TestDeviceCollector_InSync(t *testing.T) {
	devTrue := makeDevice("aabbcc000001", "AABBCC000001", "dev-true", true, metav1.ConditionTrue, "")
	devFalse := makeDevice("aabbcc000002", "AABBCC000002", "dev-false", true, metav1.ConditionFalse, "")
	devUnknown := makeDevice("aabbcc000003", "AABBCC000003", "dev-unknown", true, metav1.ConditionUnknown, "")
	devAbsent := makeDevice("aabbcc000004", "AABBCC000004", "dev-absent", true, "", "") // no condition

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(devTrue, devFalse, devUnknown, devAbsent).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_in_sync 1 if the device InSync condition is True, 0 otherwise
# TYPE shelly_device_in_sync gauge
shelly_device_in_sync{appliance="",mac="AABBCC000001",name="dev-true",room=""} 1
shelly_device_in_sync{appliance="",mac="AABBCC000002",name="dev-false",room=""} 0
shelly_device_in_sync{appliance="",mac="AABBCC000003",name="dev-unknown",room=""} 0
shelly_device_in_sync{appliance="",mac="AABBCC000004",name="dev-absent",room=""} 0
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_in_sync"); err != nil {
		t.Errorf("shelly_device_in_sync mismatch:\n%v", err)
	}
}

// TestDeviceCollector_InSyncReason verifies that a drifted device and an
// unreadable one, which both read 0 on shelly_device_in_sync, are told apart,
// and that a device without the condition emits no series.
func TestDeviceCollector_InSyncReason(t *testing.T) {
	devDrifted := makeDevice("aabbcc000001", "AABBCC000001", "dev-drifted", true, metav1.ConditionFalse, "")
	devDrifted.Status.Conditions[0].Reason = shellyv1alpha1.ReasonDrifted
	devUnreadable := makeDevice("aabbcc000002", "AABBCC000002", "dev-unreadable", true, metav1.ConditionUnknown, "")
	devUnreadable.Status.Conditions[0].Reason = shellyv1alpha1.ReasonConfigFetchFailed
	devAbsent := makeDevice("aabbcc000003", "AABBCC000003", "dev-absent", true, "", "")

	fakeClient := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(devDrifted, devUnreadable, devAbsent).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_in_sync_reason Always 1; status and reason carry the device InSync condition. Absent until the condition is first set
# TYPE shelly_device_in_sync_reason gauge
shelly_device_in_sync_reason{appliance="",mac="AABBCC000001",name="dev-drifted",reason="Drifted",room="",status="False"} 1
shelly_device_in_sync_reason{appliance="",mac="AABBCC000002",name="dev-unreadable",reason="ConfigFetchFailed",room="",status="Unknown"} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_in_sync_reason"); err != nil {
		t.Errorf("shelly_device_in_sync_reason mismatch:\n%v", err)
	}
}

// TestDeviceCollector_UpdateAvailable verifies shelly_device_update_available:
// non-empty availableFirmware -> 1, empty -> 0.
func TestDeviceCollector_UpdateAvailable(t *testing.T) {
	devUpdate := makeDevice("aabbcc002200", "AABBCC002200", "needs-update", true, metav1.ConditionTrue, "1.5.0")
	devCurrent := makeDevice("aabbcc002201", "AABBCC002201", "up-to-date", true, metav1.ConditionTrue, "")

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(devUpdate, devCurrent).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_update_available 1 if a firmware update is available for the device, 0 otherwise
# TYPE shelly_device_update_available gauge
shelly_device_update_available{appliance="",mac="AABBCC002200",name="needs-update",room=""} 1
shelly_device_update_available{appliance="",mac="AABBCC002201",name="up-to-date",room=""} 0
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_update_available"); err != nil {
		t.Errorf("shelly_device_update_available mismatch:\n%v", err)
	}
}

// TestDeviceCollector_LabelValues verifies that mac label uses status.MAC and
// name label uses status.DeviceName, falling back to object name when DeviceName is empty.
func TestDeviceCollector_LabelValues(t *testing.T) {
	// Device with DeviceName set.
	devWithName := makeDevice("aabbcc003300", "AABBCC003300", "my-plug", true, metav1.ConditionTrue, "")
	// Device with no DeviceName -- should fall back to object name.
	devNoName := makeDevice("aabbcc003301", "AABBCC003301", "", true, metav1.ConditionTrue, "")

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(devWithName, devNoName).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="",mac="AABBCC003300",name="my-plug",room=""} 1
shelly_device_online{appliance="",mac="AABBCC003301",name="aabbcc003301",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
		t.Errorf("label values mismatch:\n%v", err)
	}
}

// TestDeviceCollector_LongNames verifies that the self-reported name is limited
// to 64 characters (not bytes), and that a name set by a user is not.
func TestDeviceCollector_LongNames(t *testing.T) {
	reported := makeDevice("aabbcc003400", "AABBCC003400", strings.Repeat("é", 65), true, metav1.ConditionTrue, "")
	atLimit := makeDevice("aabbcc003401", "AABBCC003401", strings.Repeat("b", 64), true, metav1.ConditionTrue, "")
	override := makeDevice("aabbcc003402", "AABBCC003402", "plug", true, metav1.ConditionTrue, "")
	override.Spec.DisplayName = strings.Repeat("c", 65)

	fakeClient := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(reported, atLimit, override).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="",mac="AABBCC003400",name="` + strings.Repeat("é", 64) + `",room=""} 1
shelly_device_online{appliance="",mac="AABBCC003401",name="` + strings.Repeat("b", 64) + `",room=""} 1
shelly_device_online{appliance="",mac="AABBCC003402",name="` + strings.Repeat("c", 65) + `",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
		t.Errorf("name label mismatch:\n%v", err)
	}
}

// TestDeviceCollector_RegistryLabels verifies name/room/appliance resolve from
// the device registry ConfigMap: the registry name wins over the on-device name,
// spec.displayName wins over the registry, and a device with no registry entry
// falls back (name -> on-device name -> object name; room/appliance empty).
func TestDeviceCollector_RegistryLabels(t *testing.T) {
	registry := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "shelly-registry", Namespace: testNamespace},
		Data: map[string]string{
			"3c8a1fed2134": `{"name":"Sonos Living Room","room":"Garage","type":"sonos"}`,
			"3c8a1fec6fe4": `{"name":"TV","room":"Master Bedroom","type":"tv"}`,
		},
	}
	// Resolves entirely from the registry (no on-device name).
	fromRegistry := makeDevice("3c8a1fed2134", "3C8A1FED2134", "", true, metav1.ConditionTrue, "")
	// spec.displayName overrides the registry name; room/appliance still from registry.
	withOverride := makeDevice("3c8a1fec6fe4", "3C8A1FEC6FE4", "", true, metav1.ConditionTrue, "")
	withOverride.Spec.DisplayName = "Bedroom Telly"
	// No registry entry -> name falls back to the on-device name; room/appliance empty.
	noEntry := makeDevice("aabbcc999999", "AABBCC999999", "on-device-name", true, metav1.ConditionTrue, "")

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(registry, fromRegistry, withOverride, noEntry).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "shelly-registry")

	expected := `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="tv",mac="3C8A1FEC6FE4",name="Bedroom Telly",room="Master Bedroom"} 1
shelly_device_online{appliance="sonos",mac="3C8A1FED2134",name="Sonos Living Room",room="Garage"} 1
shelly_device_online{appliance="",mac="AABBCC999999",name="on-device-name",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
		t.Errorf("registry label resolution mismatch:\n%v", err)
	}
}

// countingReader counts the Get calls that reach the wrapped reader and records
// whether the last one had a deadline. A non-nil err is returned by every Get.
type countingReader struct {
	client.Reader
	gets        int
	hasDeadline bool
	err         error
}

func (r *countingReader) Get(
	ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
) error {
	r.gets++
	_, r.hasDeadline = ctx.Deadline()
	if r.err != nil {
		return r.err
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// TestDeviceCollector_RegistryReadOncePerScrape verifies that one Collect makes
// one registry read for several devices, and makes it through the registry
// reader: the device reader serves the list only.
func TestDeviceCollector_RegistryReadOncePerScrape(t *testing.T) {
	registry := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "shelly-registry", Namespace: testNamespace},
		Data: map[string]string{
			"aabbcc005500": `{"name":"Lamp","room":"Office","type":"lamp"}`,
			"aabbcc005501": `{"name":"Heater","room":"Garage","type":"heater"}`,
		},
	}
	devices := &countingReader{Reader: fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(
			makeDevice("aabbcc005500", "AABBCC005500", "", true, metav1.ConditionTrue, ""),
			makeDevice("aabbcc005501", "AABBCC005501", "", true, metav1.ConditionTrue, ""),
			makeDevice("aabbcc005502", "AABBCC005502", "fan", true, metav1.ConditionTrue, ""),
		).
		Build()}
	registryReader := &countingReader{Reader: fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithObjects(registry).
		Build()}

	col := metrics.NewDeviceCollector(devices, registryReader, testNamespace, "shelly-registry")

	ch := make(chan prometheus.Metric, 100)
	col.Collect(ch)
	if len(ch) == 0 {
		t.Fatal("Collect emitted no samples")
	}
	if registryReader.gets != 1 {
		t.Errorf("registry reader: want 1 Get per Collect, got %d", registryReader.gets)
	}
	if !registryReader.hasDeadline {
		t.Error("registry reader: want a Get with a deadline")
	}
	if devices.gets != 0 {
		t.Errorf("device reader: want no Get, got %d", devices.gets)
	}

	expected := `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="lamp",mac="AABBCC005500",name="Lamp",room="Office"} 1
shelly_device_online{appliance="heater",mac="AABBCC005501",name="Heater",room="Garage"} 1
shelly_device_online{appliance="",mac="AABBCC005502",name="fan",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
		t.Errorf("registry labels mismatch:\n%v", err)
	}
}

// TestDeviceCollector_RegistryFallback verifies that a registry that is missing
// or was never read, and an entry that cannot be parsed, leave the scrape
// intact: name falls back to the on-device name, then the object name, and
// room/appliance are empty.
func TestDeviceCollector_RegistryFallback(t *testing.T) {
	malformed := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "shelly-registry", Namespace: testNamespace},
		Data: map[string]string{
			"aabbcc006600": `{"name":`,
			"aabbcc006601": `{"name":"Heater","room":"Garage","type":"heater"}`,
		},
	}
	const header = `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
`
	const fallback = header + `shelly_device_online{appliance="",mac="AABBCC006600",name="on-device-name",room=""} 1
shelly_device_online{appliance="",mac="AABBCC006601",name="aabbcc006601",room=""} 1
`
	// A malformed entry costs its own device the labels, not the others.
	const otherEntryKept = header + `shelly_device_online{appliance="",mac="AABBCC006600",name="on-device-name",room=""} 1
shelly_device_online{appliance="heater",mac="AABBCC006601",name="Heater",room="Garage"} 1
`
	tests := []struct {
		name     string
		objects  []client.Object
		readErr  error
		expected string
	}{
		{name: "missing ConfigMap", expected: fallback},
		{name: "read error before the first read", objects: []client.Object{malformed}, readErr: errors.New("boom"), expected: fallback},
		{name: "malformed entry", objects: []client.Object{malformed}, expected: otherEntryKept},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			devices := fake.NewClientBuilder().
				WithScheme(newScheme()).
				WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
				WithObjects(
					makeDevice("aabbcc006600", "AABBCC006600", "on-device-name", true, metav1.ConditionTrue, ""),
					makeDevice("aabbcc006601", "AABBCC006601", "", true, metav1.ConditionTrue, ""),
				).
				Build()
			registryReader := &countingReader{
				Reader: fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(tt.objects...).Build(),
				err:    tt.readErr,
			}

			col := metrics.NewDeviceCollector(devices, registryReader, testNamespace, "shelly-registry")

			if err := testutil.CollectAndCompare(col, strings.NewReader(tt.expected), "shelly_device_online"); err != nil {
				t.Errorf("fallback labels mismatch:\n%v", err)
			}
		})
	}
}

// TestDeviceCollector_RegistryKept verifies what follows a successful registry
// read: a read error keeps the labels of that read, and a deleted ConfigMap
// drops them for good, also when a later read fails.
func TestDeviceCollector_RegistryKept(t *testing.T) {
	const header = `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
`
	const fromRegistry = header + `shelly_device_online{appliance="lamp",mac="AABBCC007700",name="Lamp",room="Office"} 1
`
	const fallback = header + `shelly_device_online{appliance="",mac="AABBCC007700",name="on-device-name",room=""} 1
`
	registry := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "shelly-registry", Namespace: testNamespace},
		Data:       map[string]string{"aabbcc007700": `{"name":"Lamp","room":"Office","type":"lamp"}`},
	}
	devices := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(makeDevice("aabbcc007700", "AABBCC007700", "on-device-name", true, metav1.ConditionTrue, "")).
		Build()
	registryClient := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(registry).Build()
	registryReader := &countingReader{Reader: registryClient}

	col := metrics.NewDeviceCollector(devices, registryReader, testNamespace, "shelly-registry")

	// The steps share one collector, so their order matters.
	scrape := func(step, expected string) {
		t.Helper()
		if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
			t.Errorf("%s: labels mismatch:\n%v", step, err)
		}
	}

	scrape("successful read", fromRegistry)

	registryReader.err = errors.New("boom")
	scrape("read error after a successful read", fromRegistry)

	registryReader.err = nil
	if err := registryClient.Delete(context.Background(), registry); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	scrape("ConfigMap deleted", fallback)

	registryReader.err = errors.New("boom")
	scrape("read error after the ConfigMap was deleted", fallback)
}

// TestDeviceCollector_EmptyNamespace verifies zero samples when no devices exist.
func TestDeviceCollector_EmptyNamespace(t *testing.T) {
	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	for _, name := range []string{"shelly_device_online", "shelly_device_in_sync", "shelly_device_update_available"} {
		count := testutil.CollectAndCount(col, name)
		if count != 0 {
			t.Errorf("%s: want 0 samples for empty namespace, got %d", name, count)
		}
	}
}

// TestDeviceCollector_AllThreeMetrics verifies that a single scrape emits all
// three metric families for a device in a representative state.
func TestDeviceCollector_AllThreeMetrics(t *testing.T) {
	dev := makeDevice("ddeeff001122", "DDEEFF001122", "office-plug", true, metav1.ConditionTrue, "1.6.0")

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(dev).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_in_sync 1 if the device InSync condition is True, 0 otherwise
# TYPE shelly_device_in_sync gauge
shelly_device_in_sync{appliance="",mac="DDEEFF001122",name="office-plug",room=""} 1
# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="",mac="DDEEFF001122",name="office-plug",room=""} 1
# HELP shelly_device_update_available 1 if a firmware update is available for the device, 0 otherwise
# TYPE shelly_device_update_available gauge
shelly_device_update_available{appliance="",mac="DDEEFF001122",name="office-plug",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected),
		"shelly_device_online", "shelly_device_in_sync", "shelly_device_update_available"); err != nil {
		t.Errorf("all-three-metrics mismatch:\n%v", err)
	}
}

// TestDeviceCollector_MACFallback verifies mac label falls back to object name
// when status.MAC is empty (device not yet probed).
func TestDeviceCollector_MACFallback(t *testing.T) {
	dev := makeDevice("aabbcc004400", "", "pending-device", false, "", "")

	s := newScheme()
	fakeClient := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(dev).
		Build()

	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="",mac="aabbcc004400",name="pending-device",room=""} 0
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_online"); err != nil {
		t.Errorf("MAC fallback mismatch:\n%v", err)
	}
}

// TestDeviceCollector_RestartRequired verifies the gauge tracks
// status.restartRequired, including that a device can be InSync AND pending a
// restart at the same time -- the exact state the metric exists to expose,
// since a config diff alone reports such a device as entirely healthy.
func TestDeviceCollector_RestartRequired(t *testing.T) {
	pending := makeDevice("aabbcc001200", "AABBCC001200", "subwoofer", true, metav1.ConditionTrue, "")
	pending.Status.RestartRequired = true
	clean := makeDevice("aabbcc001201", "AABBCC001201", "lamp", true, metav1.ConditionTrue, "")

	fakeClient := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(pending, clean).
		Build()
	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_restart_required 1 if the device reports a setting that needs a restart to take effect, 0 otherwise
# TYPE shelly_device_restart_required gauge
shelly_device_restart_required{appliance="",mac="AABBCC001200",name="subwoofer",room=""} 1
shelly_device_restart_required{appliance="",mac="AABBCC001201",name="lamp",room=""} 0
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_restart_required"); err != nil {
		t.Errorf("shelly_device_restart_required mismatch:\n%v", err)
	}

	// Both devices are InSync=True, so in_sync alone cannot distinguish them.
	inSync := `# HELP shelly_device_in_sync 1 if the device InSync condition is True, 0 otherwise
# TYPE shelly_device_in_sync gauge
shelly_device_in_sync{appliance="",mac="AABBCC001200",name="subwoofer",room=""} 1
shelly_device_in_sync{appliance="",mac="AABBCC001201",name="lamp",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(inSync), "shelly_device_in_sync"); err != nil {
		t.Errorf("in_sync should report both healthy, proving the new metric is load-bearing:\n%v", err)
	}
}

// A refusal counts only while its version is still pending; once installed
// or superseded it must read 0, or the alert would never clear.
func TestDeviceCollector_FirmwareUpdateRefused(t *testing.T) {
	refused := makeDevice("aabbcc001300", "AABBCC001300", "stuck", true, metav1.ConditionTrue, "")
	refused.Status.AvailableFirmware = "2.0.1"
	refused.Status.LastFirmwareUpdate = &shellyv1alpha1.FirmwareUpdateAttempt{Target: "2.0.1", Refused: true, Error: "-114"}
	installed := makeDevice("aabbcc001301", "AABBCC001301", "done", true, metav1.ConditionTrue, "")
	installed.Status.LastFirmwareUpdate = &shellyv1alpha1.FirmwareUpdateAttempt{Target: "2.0.1", Refused: true, Error: "-114"}
	accepted := makeDevice("aabbcc001302", "AABBCC001302", "fine", true, metav1.ConditionTrue, "")
	accepted.Status.AvailableFirmware = "2.0.1"
	accepted.Status.LastFirmwareUpdate = &shellyv1alpha1.FirmwareUpdateAttempt{Target: "2.0.1"}

	fakeClient := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithStatusSubresource(&shellyv1alpha1.ShellyDevice{}).
		WithObjects(refused, installed, accepted).
		Build()
	col := metrics.NewDeviceCollector(fakeClient, fakeClient, testNamespace, "")

	expected := `# HELP shelly_device_firmware_update_refused 1 if the operator's last Shelly.Update was refused and that version is still pending, 0 otherwise
# TYPE shelly_device_firmware_update_refused gauge
shelly_device_firmware_update_refused{appliance="",mac="AABBCC001300",name="stuck",room=""} 1
shelly_device_firmware_update_refused{appliance="",mac="AABBCC001301",name="done",room=""} 0
shelly_device_firmware_update_refused{appliance="",mac="AABBCC001302",name="fine",room=""} 0
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(expected), "shelly_device_firmware_update_refused"); err != nil {
		t.Errorf("shelly_device_firmware_update_refused mismatch:\n%v", err)
	}
}

// One read provides both the existing labels and the expected device set.
func TestRegisteredDeviceCoverage(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "registry", Namespace: testNamespace},
		Data: map[string]string{
			"absent":  `{"name":"Lamp"}`,
			"offline": `{}`,
			"off":     `{}`,
			"on":      `{}`,
		},
	}
	store := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(cm).Build()
	reader := &countingReader{Reader: store}
	devices := fake.NewClientBuilder().WithScheme(newScheme()).Build()
	col := metrics.NewDeviceCollector(devices, reader, testNamespace, cm.Name)
	const ready = `# HELP shelly_registered_device_ready 1 if the registered device is present, online and reports auth enabled, 0 otherwise
# TYPE shelly_registered_device_ready gauge
shelly_registered_device_ready{appliance="",mac="absent",name="Lamp",room=""} 0
shelly_registered_device_ready{appliance="",mac="offline",name="offline",room=""} 0
shelly_registered_device_ready{appliance="",mac="off",name="off",room=""} 0
`
	const last = `shelly_registered_device_ready{appliance="",mac="on",name="on",room=""} `
	const auth = `# HELP shelly_registered_device_auth_enabled 1 if the online registered device reports auth enabled, 0 otherwise
# TYPE shelly_registered_device_auth_enabled gauge
shelly_registered_device_auth_enabled{appliance="",mac="off",name="off",room=""} 0
shelly_registered_device_auth_enabled{appliance="",mac="on",name="on",room=""} 1
`
	const read = `# HELP shelly_registry_read_success 1 if the configured registry was read successfully this scrape, 0 if using fallback data
# TYPE shelly_registry_read_success gauge
shelly_registry_read_success `
	check := func(want, fresh string) {
		t.Helper()
		before := reader.gets
		err := testutil.CollectAndCompare(col, strings.NewReader(want+read+fresh+"\n"),
			"shelly_registered_device_ready", "shelly_registered_device_auth_enabled", "shelly_registry_read_success")
		if err != nil {
			t.Fatal(err)
		}
		if reader.gets != before+1 {
			t.Fatal("expected exactly one registry read per scrape")
		}
	}
	reader.err = errors.New("temporarily unavailable")
	check("", "0")
	reader.err = nil
	check(ready+last+"0\n", "1")
	for _, key := range []string{"on", "off", "offline", "other"} {
		dev := makeDevice(key, "absent", "", key != "offline", "", "")
		dev.Status.AuthEnabled = key != "off"
		if err := devices.Create(context.Background(), dev); err != nil {
			t.Fatal(err)
		}
	}
	check(ready+last+"1\n"+auth, "1")
	reader.err = errors.New("temporarily unavailable")
	check(ready+last+"1\n"+auth, "0")
	reader.err = nil
	if err := store.Delete(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
	check("", "1")
}

type overlappingReader struct {
	client.Reader
	afterGet func()
}

func (r *overlappingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	err := r.Reader.Get(ctx, key, obj, opts...)
	if next := r.afterGet; next != nil {
		r.afterGet = nil
		next()
	}
	return err
}

func TestRegistryDeletionDuringEarlierRead(t *testing.T) {
	registry := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "registry", Namespace: testNamespace},
		Data:       map[string]string{"device": `{"name":"Previous"}`},
	}
	store := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(registry,
		makeDevice("device", "device", "current", true, metav1.ConditionTrue, "")).Build()
	reader := &countingReader{Reader: store}
	delayed := &overlappingReader{Reader: reader}
	col := metrics.NewDeviceCollector(store, delayed, testNamespace, registry.Name)
	// Complete a second scrape after the first Get has copied the old data
	// but before the first scrape can publish it.
	delayed.afterGet = func() {
		if err := store.Delete(context.Background(), registry); err != nil {
			t.Error(err)
			return
		}
		testutil.CollectAndCount(col, "shelly_device_online")
	}
	testutil.CollectAndCount(col, "shelly_device_online")
	reader.err = errors.New("unavailable")
	const want = `# HELP shelly_device_online 1 if the device is online (answers discovery sweeps), 0 otherwise
# TYPE shelly_device_online gauge
shelly_device_online{appliance="",mac="device",name="current",room=""} 1
`
	if err := testutil.CollectAndCompare(col, strings.NewReader(want), "shelly_device_online"); err != nil {
		t.Error(err)
	}
}
