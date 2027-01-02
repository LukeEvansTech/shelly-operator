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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ShellyDeviceSpec holds human-set overrides. The discovery sweeper never
// writes spec; it is reserved for users (via the fleet repo) to influence
// how this device is managed.
type ShellyDeviceSpec struct {
	// Paused suspends config reconciliation for this device. Discovery
	// still updates status.
	// +optional
	Paused bool `json:"paused,omitempty"`

	// DisplayName overrides the fleet name map for this device.
	// +optional
	DisplayName string `json:"displayName,omitempty"`

	// ProfileRef pins this device to a ShellyProfile by object name (same
	// namespace), bypassing selector matching.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	ProfileRef string `json:"profileRef,omitempty"`

	// Approval names the device identity the user has approved for
	// management. The operator configures the device only while
	// status.deviceID and status.address both equal the approved values.
	// Unset means not approved; discovery never sets it.
	// +optional
	Approval *DeviceApproval `json:"approval,omitempty"`
}

// DeviceApproval is the identity a user approved. Both values are copied
// from the device's status. Approval applies whenever both values match.
type DeviceApproval struct {
	// DeviceID is the approved device id, equal to status.deviceID, e.g.
	// "shellyplusplugs-3c8a1fec8e3c".
	// +kubebuilder:validation:MinLength=1
	DeviceID string `json:"deviceID"`

	// Address is the approved host[:port], equal to status.address, e.g.
	// "10.32.8.38".
	// +kubebuilder:validation:MinLength=1
	Address string `json:"address"`
}

// FirmwareUpdateAttempt is one operator-initiated Shelly.Update call.
type FirmwareUpdateAttempt struct {
	// Time the update was requested.
	Time metav1.Time `json:"time"`

	// From is the firmware the device was running when asked.
	// +optional
	From string `json:"from,omitempty"`

	// Target is the stable version the device reported as available.
	Target string `json:"target"`

	// Error is set when the call did not come back clean: the device's
	// refusal (e.g. "-114: Resource unavailable: No update info!") or a
	// transport failure. Empty means accepted, or still being sent. Whether
	// the device then installed shows up as status.firmware changing and
	// status.availableFirmware clearing.
	// +optional
	Error string `json:"error,omitempty"`

	// Refused is true only when the device definitely did not act: an RPC
	// error, an auth failure or an HTTP status such as 429. A transport
	// error leaves it false, because the device may have accepted the
	// request and be flashing, so the operator keeps it quiet all the same.
	// +optional
	Refused bool `json:"refused,omitempty"`
}

// ShellyDeviceStatus is owned by the operator: discovery records identity
// and reachability here.
type ShellyDeviceStatus struct {
	// Address is the host[:port] the device last answered a probe at.
	// +optional
	Address string `json:"address,omitempty"`

	// DeviceID is the id the device reported in its last probe answer, e.g.
	// "shellyplusplugs-3c8a1fec8e3c".
	// +optional
	DeviceID string `json:"deviceID,omitempty"`

	// IdentityRevision tracks ID and address changes.
	// +optional
	IdentityRevision int64 `json:"identityRevision,omitempty"`

	// MAC as reported by the device (uppercase hex, no separators).
	// +kubebuilder:validation:MaxLength=17
	// +optional
	MAC string `json:"mac,omitempty"`

	// Model is the device model identifier as reported by the device,
	// e.g. "SNPL-00112UK".
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Model string `json:"model,omitempty"`

	// App is the device application name, e.g. "PlusPlugUK".
	// +kubebuilder:validation:MaxLength=64
	// +optional
	App string `json:"app,omitempty"`

	// Gen is the Shelly RPC API generation (2, 3, or 4).
	// +optional
	Gen int32 `json:"gen,omitempty"`

	// Firmware identifier, e.g. "20241011-114449/1.4.4-g6d2a586".
	// +kubebuilder:validation:MaxLength=128
	// +optional
	Firmware string `json:"firmware,omitempty"`

	// AvailableFirmware is the stable firmware version the device
	// reports as available to install (from Sys.GetStatus
	// available_updates), empty when the device is current. Beta
	// releases are ignored. Refreshed by the device controller, which
	// holds the profile's password: Sys.GetStatus needs credentials on
	// an auth-enabled device, so the discovery sweeper cannot read it.
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[0-9A-Za-z._-]{1,64}$`
	// +optional
	AvailableFirmware string `json:"availableFirmware,omitempty"`

	// AuthEnabled reports whether the device requires digest auth.
	// +optional
	AuthEnabled bool `json:"authEnabled,omitempty"`

	// RestartRequired reports the device's standing "a setting needs a
	// reboot to take effect" flag, read from Sys.GetStatus.
	//
	// It is deliberately separate from the InSync condition, because the
	// two answer different questions and InSync cannot answer this one:
	// InSync compares the device's REPORTED config against the profile, and
	// a value that needs a restart is already reported as written. So a
	// device can sit InSync=True with a setting that is not actually live.
	// Surfacing it here (rather than only as the transient RestartRequired
	// Event raised at write time) means the state survives, since Events
	// expire long before anyone reboots the device.
	// +optional
	RestartRequired bool `json:"restartRequired,omitempty"`

	// LastFirmwareUpdate records the most recent firmware update the
	// operator started on this device (profile updateWhenAvailable). It is
	// kept on status, not only as an Event, because Events expire within the
	// hour and a failed overnight update needs to be readable the next day.
	// +optional
	LastFirmwareUpdate *FirmwareUpdateAttempt `json:"lastFirmwareUpdate,omitempty"`

	// DeviceName is the name currently configured on the device itself.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	DeviceName string `json:"deviceName,omitempty"`

	// Online is true while the device answers discovery sweeps.
	// +optional
	Online bool `json:"online,omitempty"`

	// LastSeen is when the device last answered a probe.
	// +optional
	LastSeen *metav1.Time `json:"lastSeen,omitempty"`

	// MatchedProfile is the ShellyProfile currently governing this device.
	// +optional
	MatchedProfile string `json:"matchedProfile,omitempty"`

	// DriftedSections lists config sections that differ from the matched
	// profile (empty when in sync).
	// +optional
	DriftedSections []string `json:"driftedSections,omitempty"`

	// Conditions describe the device's reconciliation state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Address",type=string,JSONPath=`.status.address`
// +kubebuilder:printcolumn:name="Model",type=string,JSONPath=`.status.model`
// +kubebuilder:printcolumn:name="Device Name",type=string,JSONPath=`.status.deviceName`
// +kubebuilder:printcolumn:name="Online",type=boolean,JSONPath=`.status.online`
// +kubebuilder:printcolumn:name="Last Seen",type=date,JSONPath=`.status.lastSeen`
// +kubebuilder:printcolumn:name="In Sync",type=string,JSONPath=`.status.conditions[?(@.type=="InSync")].status`
// +kubebuilder:printcolumn:name="Firmware",type=string,JSONPath=`.status.firmware`,priority=1
// +kubebuilder:printcolumn:name="Update",type=string,JSONPath=`.status.availableFirmware`,priority=1
// +kubebuilder:printcolumn:name="Restart Req",type=boolean,JSONPath=`.status.restartRequired`,priority=1

// ShellyDevice represents one discovered Shelly Gen2+ device. Objects are
// created and maintained by the discovery sweeper (named by lowercased
// MAC); humans only edit spec.
type ShellyDevice struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ShellyDeviceSpec   `json:"spec,omitempty"`
	Status ShellyDeviceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ShellyDeviceList contains a list of ShellyDevice.
type ShellyDeviceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ShellyDevice `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ShellyDevice{}, &ShellyDeviceList{})
}
