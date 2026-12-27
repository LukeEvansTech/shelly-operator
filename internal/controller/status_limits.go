package controller

import (
	"context"
	"regexp"
	"time"
	"unicode/utf8"

	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

var versionPattern = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)

// Never shorten a version into a different update target.
func stableVersion(version string) string {
	if !versionPattern.MatchString(version) {
		return ""
	}
	return version
}

// Bring pre-limit records into range even for devices no longer swept.
// Competing discovery updates win and the next reconcile tries again.
func (r *ShellyDeviceReconciler) trimLegacyStatus(ctx context.Context, dev *shellyv1alpha1.ShellyDevice) error {
	status := dev.Status
	if !limitStatus(&status) {
		return nil
	}
	// The settle check compares the running version with the complete
	// value recorded at the start of an update. Keep that pair intact.
	if status.Firmware != dev.Status.Firmware {
		if active, _ := updateInFlight(dev, time.Now()); active {
			return nil
		}
	}
	base := dev.DeepCopy()
	dev.Status = status
	return r.Status().Patch(ctx, dev, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

func limitStatus(status *shellyv1alpha1.ShellyDeviceStatus) bool {
	changed := false
	shorten := func(field *string, limit int) {
		if utf8.RuneCountInString(*field) > limit {
			*field = string([]rune(*field)[:limit])
			changed = true
		}
	}
	shorten(&status.Model, 64)
	shorten(&status.App, 64)
	shorten(&status.Firmware, 128)
	shorten(&status.DeviceName, 128)
	if len(status.MAC) > 17 {
		// Let discovery restore the identifier in full.
		status.MAC = ""
		changed = true
	}
	if status.AvailableFirmware != stableVersion(status.AvailableFirmware) {
		status.AvailableFirmware = ""
		changed = true
	}
	return changed
}
