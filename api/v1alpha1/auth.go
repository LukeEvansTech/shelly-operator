package v1alpha1

import (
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
