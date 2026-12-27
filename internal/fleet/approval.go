package fleet

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

// ErrOtherDevice: the approved address is now used by a different device.
var ErrOtherDevice = errors.New("another device answers at the approved address")

// VerifyDevice asks addr who it is, without credentials, and returns
// ErrOtherDevice when that is not the device with this MAC. Discovery gives a
// replacement its own object, so until the old one is marked offline it still
// looks approved at an address it no longer has. Call this before sending
// the profile's credentials or configuration.
func VerifyDevice(ctx context.Context, hc *http.Client, addr, mac string) error {
	// hc may be nil, and http.DefaultClient has no timeout of its own.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := shelly.Probe(ctx, hc, addr)
	if err != nil {
		return err
	}
	if !strings.EqualFold(info.MAC, mac) {
		return ErrOtherDevice
	}
	return nil
}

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
