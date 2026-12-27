package discovery

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

func TestApplyDeviceCreatesAndUpdates(t *testing.T) {
	ctx := context.Background()
	ns := newNamespace(t)
	now := time.Now()

	f := Found{Host: "10.32.8.38", Info: &shelly.DeviceInfo{
		ID: "shellyplusplug-3c8a1fec8e3c", MAC: "3C8A1FEC8E3C",
		Model: "SNPL-00112UK", App: "PlusPlugUK", Gen: 2,
		Firmware: "fw-1", AuthEnabled: false, Name: "",
	}}
	if err := applyDevice(ctx, k8sClient, ns, now, f, true); err != nil {
		t.Fatal(err)
	}

	var dev shellyv1alpha1.ShellyDevice
	key := types.NamespacedName{Namespace: ns, Name: "3c8a1fec8e3c"}
	if err := k8sClient.Get(ctx, key, &dev); err != nil {
		t.Fatal(err)
	}
	if dev.Labels[shellyv1alpha1.LabelModel] != "SNPL-00112UK" ||
		dev.Labels[shellyv1alpha1.LabelApp] != "PlusPlugUK" ||
		dev.Labels[shellyv1alpha1.LabelGen] != "2" {
		t.Errorf("labels = %v", dev.Labels)
	}
	if dev.Status.Address != "10.32.8.38" || !dev.Status.Online || dev.Status.Firmware != "fw-1" {
		t.Errorf("status = %+v", dev.Status)
	}
	if dev.Status.DeviceID != "shellyplusplug-3c8a1fec8e3c" {
		t.Errorf("status.deviceID = %q", dev.Status.DeviceID)
	}
	if dev.Spec.Approval != nil {
		t.Errorf("discovery must not approve a device: %+v", dev.Spec.Approval)
	}
	if dev.Status.LastSeen == nil || dev.Status.LastSeen.Unix() != now.Unix() {
		t.Errorf("lastSeen = %v, want %v", dev.Status.LastSeen, now)
	}

	// User sets spec; a later sweep must preserve it while updating status.
	dev.Spec.DisplayName = "office-desk"
	if err := k8sClient.Update(ctx, &dev); err != nil {
		t.Fatal(err)
	}

	f2 := f
	f2.Host = "10.32.8.99"
	f2.Info = &shelly.DeviceInfo{
		ID: f.Info.ID, MAC: f.Info.MAC, Model: f.Info.Model, App: f.Info.App,
		Gen: f.Info.Gen, Firmware: "fw-2", AuthEnabled: true, Name: "PDU-01",
	}
	later := now.Add(time.Minute)
	if err := applyDevice(ctx, k8sClient, ns, later, f2, true); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(ctx, key, &dev); err != nil {
		t.Fatal(err)
	}
	if dev.Spec.DisplayName != "office-desk" {
		t.Errorf("spec clobbered: %+v", dev.Spec)
	}
	if dev.Status.Address != "10.32.8.99" || dev.Status.Firmware != "fw-2" ||
		!dev.Status.AuthEnabled || dev.Status.DeviceName != "PDU-01" {
		t.Errorf("status not refreshed: %+v", dev.Status)
	}
}

func TestApplyDeviceKeepsIdentityAndUserLabels(t *testing.T) {
	ctx := context.Background()
	ns := newNamespace(t)
	now := time.Now()

	f := Found{Host: "10.32.8.40", Info: &shelly.DeviceInfo{
		ID: "dev-aabbccddee10", MAC: "AABBCCDDEE10",
		Model: "SNPL-00112UK", App: "PlusPlugUK", Gen: 2,
	}}
	if err := applyDevice(ctx, k8sClient, ns, now, f, true); err != nil {
		t.Fatal(err)
	}

	var dev shellyv1alpha1.ShellyDevice
	key := types.NamespacedName{Namespace: ns, Name: "aabbccddee10"}
	if err := k8sClient.Get(ctx, key, &dev); err != nil {
		t.Fatal(err)
	}
	dev.Labels["user/zone"] = "rack-1"
	if err := k8sClient.Update(ctx, &dev); err != nil {
		t.Fatal(err)
	}

	// A conflicting report must leave the established identity intact.
	f2 := f
	f2.Info = &shelly.DeviceInfo{
		ID: f.Info.ID, MAC: f.Info.MAC, Model: f.Info.Model,
		App: "PlusPlugUKv2", Gen: 3,
	}
	if err := applyDevice(ctx, k8sClient, ns, now, f2, true); err == nil {
		t.Fatal("expected identity conflict")
	}
	if err := k8sClient.Get(ctx, key, &dev); err != nil {
		t.Fatal(err)
	}
	if dev.Status.App != f.Info.App || dev.Status.Gen != int32(f.Info.Gen) || dev.Labels[shellyv1alpha1.LabelApp] != f.Info.App || shellyv1alpha1.DiscoveryReady(&dev) {
		t.Errorf("identity changed: %v", dev.Labels)
	}
	if dev.Labels["user/zone"] != "rack-1" {
		t.Errorf("user label clobbered: %v", dev.Labels)
	}
}
