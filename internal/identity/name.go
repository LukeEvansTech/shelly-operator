// Package identity shares device naming between discovery and the RPC client.
package identity

import "strings"

// DeviceObjectName normalizes the reported MAC to its object name.
func DeviceObjectName(mac string) string {
	mac = strings.NewReplacer(":", "", "-", "").Replace(mac)
	return strings.ToLower(mac)
}
