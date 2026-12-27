package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/drift"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

// A new approval can be valid in its own right, even for the same address.
// Only the original object and generation may continue this run.
func sameApproval(start, current *shellyv1alpha1.ShellyDevice) bool {
	return current.UID == start.UID && current.Generation == start.Generation &&
		current.DeletionTimestamp.IsZero() && !current.Spec.Paused && current.Status.Online &&
		current.Status.Address == start.Status.Address && current.Status.DeviceID == start.Status.DeviceID &&
		fleet.Approved(current) && shellyv1alpha1.DiscoveryReady(current)
}

// A failed API read can carry the same URL error as a device transport failure.
var errApprovalRead = errors.New("reading device approval")

// Read directly before sending a request or merging results after a conflict.
func (r *ShellyDeviceReconciler) currentDevice(ctx context.Context, start *shellyv1alpha1.ShellyDevice) (*shellyv1alpha1.ShellyDevice, error) {
	if r.Reader == nil {
		return nil, errors.New("checking device approval requires a direct reader")
	}
	var current shellyv1alpha1.ShellyDevice
	if err := r.Reader.Get(ctx, client.ObjectKeyFromObject(start), &current); err != nil {
		return nil, fmt.Errorf("%w: %w", errApprovalRead, err)
	}
	if !sameApproval(start, &current) || shellyv1alpha1.DeviceObjectName(current.Status.MAC) != start.Name {
		return nil, fleet.ErrOtherDevice
	}
	return &current, nil
}

// sendCheck runs before every request of this run, so a withdrawn approval or
// a removed registry entry also stops a run that has already started.
func (r *ShellyDeviceReconciler) sendCheck(start *shellyv1alpha1.ShellyDevice) func(context.Context) error {
	return func(ctx context.Context) error {
		if _, err := r.currentDevice(ctx, start); err != nil {
			return err
		}
		err := r.checkRegistered(ctx, start)
		if err == nil || errors.Is(err, fleet.ErrNotRegistered) {
			return err
		}
		return fmt.Errorf("%w: %w", errApprovalRead, err)
	}
}

func (r *ShellyDeviceReconciler) checkRegistered(ctx context.Context, dev *shellyv1alpha1.ShellyDevice) error {
	return fleet.CheckRegistered(ctx, r.Reader, dev, r.RegistryName, r.DevicePolicy)
}

// finishUnregistered ends a run for a device that may not be managed because
// of the registry. A device without an entry also loses its session and the
// labels an earlier entry gave it, so no profile selects on them. Its approval
// is the user's and stays: it applies again once the entry is back, as long as
// the ID and address still match.
func (r *ShellyDeviceReconciler) finishUnregistered(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, err error) (ctrl.Result, error) {
	if errors.Is(err, fleet.ErrNotRegistered) {
		r.pruneClients(client.ObjectKeyFromObject(dev), nil)
		err = r.stampRegistry(ctx, dev)
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		if err == nil {
			return r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonNotRegistered,
				fmt.Sprintf("device has no entry in the registry; add one to the ConfigMap %q", r.RegistryName), nil, "")
		}
	}
	return r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
		err.Error(), nil, dev.Status.MatchedProfile)
}

// mayContinue checks, after the registry labels were stamped, that the
// approval is the one this run started with. When the policy needs the
// registry, the new labels must also still select the same profile.
func (r *ShellyDeviceReconciler) mayContinue(
	start, dev *shellyv1alpha1.ShellyDevice, profile *shellyv1alpha1.ShellyProfile, profiles []shellyv1alpha1.ShellyProfile,
) bool {
	if !sameApproval(start, dev) {
		return false
	}
	if !r.DevicePolicy.NeedsRegistry() {
		return true
	}
	match, _ := drift.MatchProfile(dev, profiles)
	return match != nil && match.Name == profile.Name
}

func (r *ShellyDeviceReconciler) readConfig(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, c *shelly.Client, hadAuth bool) (map[string]json.RawMessage, error) {
	if shellyv1alpha1.DeviceObjectName(dev.Status.MAC) != dev.Name {
		r.dropClient(c)
		return nil, fleet.ErrOtherDevice
	}
	if hadAuth || shellyv1alpha1.AuthRequired(&dev.Status) {
		c.RequireAuth()
	}
	// Discovery may report auth off while a previous challenge is still
	// cached. Ask for a new challenge before accepting that device's config.
	if c.RequiresAuth() && !dev.Status.AuthEnabled {
		c.ForgetChallenge()
	}
	actual, err := c.GetConfig(ctx)
	// Capture existing enrollment, including a challenge learned during a
	// live read, even when the configured password was rejected.
	if c.RequiresAuth() {
		if saveErr := r.rememberAuth(ctx, dev); saveErr != nil {
			return nil, saveErr
		}
	}
	return actual, err
}

func (r *ShellyDeviceReconciler) configFailure(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, c *shelly.Client, password, profile string, err error) (ctrl.Result, error) {
	if errors.Is(err, fleet.ErrNotRegistered) {
		// Removed during this run. The next one records it.
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	reason := shellyv1alpha1.ReasonConfigFetchFailed
	msg := fmt.Sprintf("fetching device config: %v", err)
	if c.IdentityChanged() || errors.Is(err, fleet.ErrOtherDevice) {
		reason = shellyv1alpha1.ReasonPendingApproval
		msg = "the device identity changed. Check the discovery record before approving it again"
	} else if _, ok := errors.AsType[*shelly.AuthError](err); ok {
		reason = shellyv1alpha1.ReasonAuthRequired
		if password == "" {
			msg = "device requires auth and no password is configured (set spec.config.auth.passwordSecretRef)"
		} else {
			msg = "configured password rejected by device; check the device and restore the previous password in the Secret"
		}
	}
	return r.finish(ctx, dev, metav1.ConditionUnknown, reason, msg, nil, profile)
}

// Status updates use resourceVersion so a concurrent discovery or disable
// cannot be overwritten. Keep the working copy unchanged on failure.
func (r *ShellyDeviceReconciler) rememberAuth(ctx context.Context, dev *shellyv1alpha1.ShellyDevice) error {
	next := dev.DeepCopy()
	if !shellyv1alpha1.RememberAuth(next) {
		return nil
	}
	if err := r.Status().Update(ctx, next); err != nil {
		return fmt.Errorf("recording authentication requirement: %w", err)
	}
	*dev = *next
	return nil
}

// A stale informer entry must not turn a Wi-Fi write into first enrollment.
func (r *ShellyDeviceReconciler) checkEnrollment(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, c *shelly.Client) error {
	if c.RequiresAuth() {
		return nil
	}
	current, err := r.currentDevice(ctx, dev)
	if err != nil {
		return err
	}
	if shellyv1alpha1.AuthRequired(&current.Status) {
		c.RequireAuth()
	}
	return nil
}

func (r *ShellyDeviceReconciler) applyAuth(ctx context.Context, c *shelly.Client, dev *shellyv1alpha1.ShellyDevice, enable bool, password string) error {
	if enable && password == "" {
		return fmt.Errorf("no password available (set spec.config.auth.passwordSecretRef)")
	}
	info, err := c.ProbeIdentity(ctx)
	if err != nil {
		return fmt.Errorf("probing for device id: %w", err)
	}
	if enable {
		// Write ahead of the RPC. A restart or lost response after SetAuth
		// must not re-open first enrollment. This attempt alone can enroll.
		if shellyv1alpha1.AuthRequired(&dev.Status) {
			c.RequireAuth()
		}
		if err := r.rememberAuth(ctx, dev); err != nil {
			return err
		}
	} else {
		password = ""
		c.RequireAuth()
	}
	if err := c.SetAuth(ctx, info.ID, password); err != nil {
		return err
	}

	// Retry only the status write, never the device change.
	if err := r.saveAuthChange(ctx, dev, enable); err != nil {
		r.dropClient(c)
		return fmt.Errorf("recording auth change: %w", err)
	}
	return nil
}

func (r *ShellyDeviceReconciler) saveAuthChange(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, enable bool) error {
	next := dev.DeepCopy()
	for attempt := 0; ; attempt++ {
		if enable {
			next.Status.AuthEnabled = true
			shellyv1alpha1.RememberAuth(next)
		} else {
			shellyv1alpha1.ConfirmAuthDisabled(next)
		}
		err := r.Status().Update(ctx, next)
		if err == nil {
			*dev = *next
			return nil
		}
		if attempt >= 2 || !apierrors.IsConflict(err) {
			return err
		}
		// Merge into the current object, never an informer copy or a
		// replacement that happens to have the same name.
		next, err = r.currentDevice(ctx, dev)
		if err != nil {
			return err
		}
	}
}
