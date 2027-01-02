package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

// applyDevice returns nil only after saving the observed address. It creates
// a ShellyDevice on first sight and repairs missing or stale selector labels.
// Only a single matching observation can consume a verified identity change.
// Spec and status fields owned by other controllers are left alone.
// f.Info must be non-nil with a non-empty MAC. The prober guarantees this.
func applyDevice(ctx context.Context, c client.Client, namespace string, now time.Time, f Found, unique bool) error {
	name := shellyv1alpha1.DeviceObjectName(f.Info.MAC)
	labels := shellyv1alpha1.DeviceLabels(f.Info.Model, f.Info.App, int32(f.Info.Gen))

	var dev shellyv1alpha1.ShellyDevice
	err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &dev)
	switch {
	case apierrors.IsNotFound(err):
		dev = shellyv1alpha1.ShellyDevice{ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: name, Labels: labels,
		}}
		if err := c.Create(ctx, &dev); err != nil {
			return fmt.Errorf("discovery: create %s: %w", name, err)
		}
	case err != nil:
		return fmt.Errorf("discovery: get %s: %w", name, err)
	default:
		changed := identityChanged(&dev.Status, f)
		if changed {
			if !unique || !acceptsChange(&dev, f) {
				return recordConflict(ctx, c, &dev)
			}
			// Consume acceptance with the label update. If a concurrent
			// write prevents the status update, require fresh acceptance.
			delete(dev.Annotations, acceptDiscovery)
		}
		if changed || !hasLabels(dev.Labels, labels) {
			if dev.Labels == nil {
				dev.Labels = map[string]string{}
			}
			maps.Copy(dev.Labels, labels)
			if err := c.Update(ctx, &dev); err != nil {
				return fmt.Errorf("discovery: update labels %s: %w", name, err)
			}
		}
	}

	if unique {
		meta.RemoveStatusCondition(&dev.Status.Conditions, shellyv1alpha1.ConditionDiscoveryConflict)
	} else {
		// Continue refreshing the recorded address without resuming matching.
		markAmbiguous(&dev)
	}
	// Keep a move and return visible to an in-progress reconcile even
	// when both observations happen between its API reads.
	if dev.Status.Address != f.Host || dev.Status.DeviceID != f.Info.ID {
		dev.Status.IdentityRevision++
	}
	dev.Status.Address = f.Host
	dev.Status.DeviceID = f.Info.ID
	dev.Status.MAC = f.Info.MAC
	dev.Status.Model = f.Info.Model
	dev.Status.App = f.Info.App
	dev.Status.Gen = int32(f.Info.Gen)
	dev.Status.Firmware = f.Info.Firmware
	shellyv1alpha1.ObserveAuth(&dev, now, f.Info.AuthEnabled)
	dev.Status.DeviceName = f.Info.Name
	dev.Status.Online = true
	dev.Status.LastSeen = &metav1.Time{Time: now}
	if err := c.Status().Update(ctx, &dev); err != nil {
		return fmt.Errorf("discovery: update status %s: %w", name, err)
	}
	return nil
}

// hasLabels reports whether have contains every key/value in want.
func hasLabels(have, want map[string]string) bool {
	for k, v := range want {
		if got, ok := have[k]; !ok || got != v {
			return false
		}
	}
	return true
}

const acceptDiscovery = "shelly.thirdimpact.io/accept-discovery"

func identityChanged(st *shellyv1alpha1.ShellyDeviceStatus, f Found) bool {
	// An observation can have empty display fields. They still contribute
	// to the selector labels after the first completed sweep.
	observed := st.LastSeen != nil
	return ((observed || st.Model != "") && st.Model != f.Info.Model) ||
		((observed || st.App != "") && st.App != f.Info.App) ||
		(st.Gen != 0 && st.Gen != int32(f.Info.Gen))
}

// Acceptance is for one verified observation, independent of approval for
// configuration. Require all five fields, including any empty display names.
func acceptsChange(dev *shellyv1alpha1.ShellyDevice, f Found) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(dev.Annotations[acceptDiscovery]), &fields) != nil || len(fields) != 5 {
		return false
	}
	for k, want := range map[string]string{
		"deviceID": f.Info.ID, "address": f.Host, "model": f.Info.Model, "app": f.Info.App,
	} {
		var got *string
		if json.Unmarshal(fields[k], &got) != nil || got == nil || *got != want {
			return false
		}
	}
	var gen int
	return json.Unmarshal(fields["gen"], &gen) == nil && gen == f.Info.Gen
}

func recordConflict(ctx context.Context, c client.Client, dev *shellyv1alpha1.ShellyDevice) error {
	if meta.SetStatusCondition(&dev.Status.Conditions, metav1.Condition{
		Type:               shellyv1alpha1.ConditionDiscoveryConflict,
		Status:             metav1.ConditionTrue,
		Reason:             "IdentityChanged",
		Message:            "Verify the new model, app and generation before setting the accept-discovery annotation.",
		ObservedGeneration: dev.Generation,
	}) {
		if err := c.Status().Update(ctx, dev); err != nil {
			return fmt.Errorf("discovery: record identity change for %s: %w", dev.Name, err)
		}
	}
	return fmt.Errorf("discovery: identity differs from the recorded model, app or generation for %s", dev.Name)
}

func markAmbiguous(dev *shellyv1alpha1.ShellyDevice) bool {
	return meta.SetStatusCondition(&dev.Status.Conditions, metav1.Condition{
		Type:               shellyv1alpha1.ConditionDiscoveryConflict,
		Status:             metav1.ConditionTrue,
		Reason:             "MultipleClaims",
		Message:            "Waiting for one address to report this device.",
		ObservedGeneration: dev.Generation,
	})
}
