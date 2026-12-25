package fleet

import (
	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

// Approved reports whether a user has approved dev as discovery currently
// sees it: spec.approval must equal status.deviceID and status.address. It is
// the one gate for every path that talks to a device with the profile's
// credentials or configuration, so check it before resolving either. A name
// map or registry entry is not an approval.
func Approved(dev *shellyv1alpha1.ShellyDevice) bool {
	a := dev.Spec.Approval
	return a != nil && a.DeviceID != "" && a.Address != "" &&
		a.DeviceID == dev.Status.DeviceID && a.Address == dev.Status.Address
}
