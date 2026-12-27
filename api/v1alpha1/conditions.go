package v1alpha1

// ConditionInSync reports whether a device's configuration matches its
// matched ShellyProfile.
const ConditionInSync = "InSync"

// Reasons for the InSync condition.
const (
	ReasonInSync  = "InSync"
	ReasonDrifted = "Drifted"
	// ReasonNoProfile: no ShellyProfile selector matches this device.
	ReasonNoProfile = "NoProfile"
	// ReasonProfileNotFound: spec.profileRef names a profile that does not exist.
	ReasonProfileNotFound = "ProfileNotFound"
	ReasonOffline         = "Offline"
	ReasonPaused          = "Paused"
	// ReasonPendingApproval: spec.approval is unset, or does not equal the
	// device's current status.deviceID and status.address. The operator
	// sends the device nothing until a user approves it.
	ReasonPendingApproval = "PendingApproval"
	// ReasonNotRegistered: --device-policy needs an entry in the registry
	// ConfigMap and the device has none, for example because it was removed.
	// The operator sends the device nothing until it has one.
	ReasonNotRegistered     = "NotRegistered"
	ReasonConfigFetchFailed = "ConfigFetchFailed"
	// ReasonAuthRequired: the device requires digest auth credentials the
	// controller does not have yet (configure
	// spec.config.auth.passwordSecretRef).
	ReasonAuthRequired = "AuthRequired"
	// ReasonApplyFailed: enforcement wrote to the device and a section
	// apply failed; earlier sections may have been applied.
	ReasonApplyFailed = "ApplyFailed"
	// ReasonCredentialsError: the profile references a password Secret
	// that cannot be resolved (missing Secret, credential label or key, or API error).
	ReasonCredentialsError = "CredentialsError"
	// ReasonNotConverging: enforcement wrote the drifted sections but the
	// device still reports the same drift; writes are paused for these
	// sections until the diff changes (protects device flash from rewrite
	// loops).
	ReasonNotConverging = "NotConverging"
	// ReasonWifiApplied: enforcement wrote wifi configuration and the
	// device then became unreachable at its old address -- expected when
	// it moved to a new network. Discovery updates status.address when
	// the device reappears; ensure --discovery-cidrs covers the new
	// subnet, then approve the new address.
	ReasonWifiApplied = "WifiApplied"
)
