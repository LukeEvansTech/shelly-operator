package v1alpha1

import (
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ConditionAuthRequired remembers enrollment independently of the latest
// discovery observation. Only a successful explicit disable clears it.
const ConditionAuthRequired = "AuthRequired"

// AuthRequired includes devices discovered before the condition was added.
func AuthRequired(st *ShellyDeviceStatus) bool {
	return st.AuthEnabled || meta.IsStatusConditionTrue(st.Conditions, ConditionAuthRequired)
}

// RememberAuth records the requirement without changing the observed state.
func RememberAuth(dev *ShellyDevice) bool {
	return meta.SetStatusCondition(&dev.Status.Conditions, metav1.Condition{
		Type:               ConditionAuthRequired,
		Status:             metav1.ConditionTrue,
		Reason:             "DeviceEnrollment",
		Message:            "Require a digest challenge before changing credentials or Wi-Fi settings.",
		ObservedGeneration: dev.Generation,
	})
}

// ConfirmAuthDisabled records a successful explicit disable. Keep the
// transition time so a sweep already in progress cannot restore enrollment.
func ConfirmAuthDisabled(dev *ShellyDevice) {
	dev.Status.AuthEnabled = false
	meta.SetStatusCondition(&dev.Status.Conditions, metav1.Condition{
		Type:               ConditionAuthRequired,
		Status:             metav1.ConditionFalse,
		Reason:             "Disabled",
		Message:            "Device confirmed the requested authentication change.",
		ObservedGeneration: dev.Generation,
	})
}

// ObserveAuth accepts evidence collected after the last confirmed disable.
// Sweep start precedes every probe. Conditions have one-second precision
// on the wire, so the confirmed change wins a tie.
func ObserveAuth(dev *ShellyDevice, started time.Time, enabled bool) {
	last := meta.FindStatusCondition(dev.Status.Conditions, ConditionAuthRequired)
	if last != nil && last.Status == metav1.ConditionFalse && !started.Truncate(time.Second).After(last.LastTransitionTime.Time) {
		return
	}
	if dev.Status.AuthEnabled || enabled {
		RememberAuth(dev)
	}
	dev.Status.AuthEnabled = enabled
}
