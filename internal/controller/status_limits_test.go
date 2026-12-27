package controller

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestLegacyStatusBounds(t *testing.T) {
	short, long := strings.Repeat("é", 64), strings.Repeat("界", 128)
	mac := strings.Repeat("ab:", 5) + "cd"
	st := shellyv1alpha1.ShellyDeviceStatus{
		MAC: mac, Model: short, App: short + "x", Firmware: long + "a",
		DeviceName: long + "b", AvailableFirmware: strings.Repeat("1", 65),
	}
	if !limitStatus(&st) || st.MAC != mac || st.Model != short || st.App != short ||
		st.Firmware != long || st.DeviceName != long || st.AvailableFirmware != "" || limitStatus(&st) {
		t.Fatal("expected a single correction preserving whole characters")
	}
	st.MAC += "a"
	if !limitStatus(&st) || st.MAC != "" {
		t.Fatal("oversized identifier should be cleared")
	}
}

func TestStableVersionCandidate(t *testing.T) {
	for _, v := range []string{"1.4.5-rc_1", strings.Repeat("A", 64)} {
		if stableVersion(v) != v {
			t.Error("changed a supported version")
		}
	}
	for _, v := range []string{"", "é", "1.2\n", "two words", strings.Repeat("b", 65)} {
		if stableVersion(v) != "" {
			t.Error("unexpected version candidate")
		}
	}
	fake := &shellytest.Device{RestartRequired: true, AvailableUpdates: map[string]any{
		"stable": map[string]any{"version": strings.Repeat("a", 65)},
	}}
	srv := shellytest.New(fake)
	defer srv.Close()
	dev := &shellyv1alpha1.ShellyDevice{}
	dev.Status.RestartRequired = true
	r := &ShellyDeviceReconciler{}
	c := shelly.NewClient(hostOf(srv.URL))
	read := r.stampSysStatus(t.Context(), c, dev)
	if !read.fresh || !read.restartRequired || read.availableFirmware != "" {
		t.Fatal("restart should remain current without an update candidate")
	}
}

func TestUnsupportedCandidateInsideUpdateWindow(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("a", 12)
	fake := pendingUpdateDevice(name, name)
	fake.AvailableUpdates = map[string]any{"stable": map[string]any{"version": strings.Repeat("a", 65)}}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
	createUpdateProfile(t, ns, shellyv1alpha1.ModeEnforce, windowAround(-time.Hour, time.Hour))
	r, _ := newReconciler()
	got := reconcile(t, r, ns, name)
	if len(fake.RecordedCalls()) == 0 || got.Status.AvailableFirmware != "" ||
		got.Status.LastFirmwareUpdate != nil || updateCalls(fake) != 0 {
		t.Fatal("expected a live check without scheduling an update")
	}
}

func TestLegacyFirmwareDuringInstallation(t *testing.T) {
	old := strings.Repeat("a", 129)
	dev := &shellyv1alpha1.ShellyDevice{}
	dev.Status.Firmware = old
	dev.Status.LastFirmwareUpdate = &shellyv1alpha1.FirmwareUpdateAttempt{
		Time: metav1.Now(), From: old, Target: "2.0.1",
	}
	r, _ := newReconciler()
	if err := r.trimLegacyStatus(t.Context(), dev); err != nil {
		t.Fatal(err)
	}
	if active, _ := updateInFlight(dev, time.Now()); !active || dev.Status.Firmware != old {
		t.Fatal("expected to retain the running version during installation")
	}
}
