package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/drift"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

// +kubebuilder:rbac:groups=shelly.thirdimpact.io,resources=shellydevices,verbs=get;list;watch
// +kubebuilder:rbac:groups=shelly.thirdimpact.io,resources=shellydevices/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=shelly.thirdimpact.io,resources=shellyprofiles,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

// ShellyDeviceReconciler matches each ShellyDevice to a ShellyProfile,
// reports drift on the InSync condition, and (for enforce-mode profiles)
// corrects it by writing drifted sections to the device, safest-first
// with auth second-to-last and wifi dead last. It does so only for devices
// a user has approved (see fleet.Approved).
type ShellyDeviceReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	// Reader uses mgr.GetAPIReader() for current device approvals and
	// for ConfigMaps and Secrets that need no informers.
	Reader client.Reader

	// HTTP overrides the device RPC client (nil = shelly default, 10s).
	HTTP *http.Client

	// InventoryApproved checks eligibility for optional read-only inventory.
	// Nil disables the extra reads and removes the condition on the next finish.
	InventoryApproved func(*shellyv1alpha1.ShellyDevice) bool

	// NameMapName is the ConfigMap (in the device's namespace) mapping
	// lowercased MAC -> desired device name. "" disables the name map.
	NameMapName string

	// RegistryName is the ConfigMap (in the device's namespace) holding
	// per-device inventory metadata (name, room, type, note) keyed by
	// lowercased MAC. "" disables the registry.
	RegistryName string

	// DevicePolicy says whether a device also needs a registry entry and a
	// password of its own. "" is fleet.PolicyApproved, which needs neither.
	DevicePolicy fleet.DevicePolicy

	// Interval is the steady-state requeue (jittered, +/-10%); default 5m.
	Interval time.Duration

	deadlines deadlineHistory

	// UpdateSpacing is the minimum gap between two operator-initiated
	// firmware updates anywhere in the fleet; default 2m. See updateIfAvailable.
	UpdateSpacing time.Duration

	// updateMu guards lastUpdateStart.
	updateMu sync.Mutex
	// lastUpdateStart is when the most recent Shelly.Update was sent.
	lastUpdateStart time.Time

	// clientMu guards clients.
	clientMu sync.Mutex
	clients  map[deviceKey]*deviceClientEntry
}

type deviceKey struct {
	object client.ObjectKey
	uid    types.UID
	addr   string
}

type deviceClientEntry struct {
	deviceID string
	password string
	client   *shelly.Client
}

// Reconcile checks one device for drift against its matched profile.
func (r *ShellyDeviceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, runErr error) {
	var dev shellyv1alpha1.ShellyDevice
	waiting := false
	defer func() {
		result, runErr = r.deadlines.finish(ctx, req.NamespacedName, dev.UID, r.interval(), result, runErr, waiting)
	}()
	if err := r.Get(ctx, req.NamespacedName, &dev); err != nil {
		if apierrors.IsNotFound(err) {
			r.pruneClients(req.NamespacedName, nil)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Retire old sessions even when a previous deadline delays this run.
	deleting := !dev.DeletionTimestamp.IsZero()
	key := deviceKey{object: req.NamespacedName, uid: dev.UID, addr: dev.Status.Address}
	if deleting || !dev.Status.Online || !fleet.Approved(&dev) {
		r.pruneClients(req.NamespacedName, nil)
	} else {
		r.pruneClients(req.NamespacedName, &key)
	}
	if wait, skip := r.deadlines.beforeRun(req.NamespacedName, dev.UID, deleting); skip {
		waiting = true
		return ctrl.Result{RequeueAfter: wait}, nil
	}

	if err := r.trimLegacyStatus(ctx, &dev); err != nil {
		return ctrl.Result{}, err
	}
	return r.reconcileDevice(ctx, dev, key)
}

// reconcileDevice works on this run's copy. Patches can refresh it while
// Reconcile tracks the deadline for the original UID.
func (r *ShellyDeviceReconciler) reconcileDevice(ctx context.Context, dev shellyv1alpha1.ShellyDevice, key deviceKey) (result ctrl.Result, runErr error) {
	var gate registration
	if r.DevicePolicy.NeedsRegistry() {
		if !dev.DeletionTimestamp.IsZero() {
			return ctrl.Result{}, nil
		}
		if err := gate.load(ctx, r, &dev); err != nil {
			return r.finishUnregistered(ctx, &dev, err)
		}
		// Also catch a removal during the last request or a best-effort read.
		defer func() {
			if runErr == nil {
				result, runErr = gate.finish(ctx, r, &dev, result)
			}
		}()
	}
	if dev.Spec.Paused {
		return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonPaused,
			"reconciliation paused via spec.paused", nil, dev.Status.MatchedProfile)
	}
	if !dev.Status.Online {
		return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonOffline,
			"device offline; skipping drift check", nil, dev.Status.MatchedProfile)
	}
	if !fleet.Approved(&dev) {
		msg := "device not approved; set spec.approval to its status.deviceID and status.address"
		if dev.Spec.Approval != nil {
			msg = "status.deviceID or status.address differs from spec.approval; check the device and update spec.approval"
		}
		return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonPendingApproval,
			msg, nil, dev.Status.MatchedProfile)
	}
	// An update the operator started is still installing: send the device
	// nothing -- no config write, no reboot -- until it settles.
	if inFlight, wait := updateInFlight(&dev, time.Now()); inFlight {
		return ctrl.Result{RequeueAfter: wait}, nil
	}

	// A label update and its status update can arrive separately.
	if !shellyv1alpha1.DiscoveryReady(&dev) {
		return ctrl.Result{RequeueAfter: r.jitter()}, nil
	}

	inventoryStart := r.inventoryTarget(&dev)
	var profiles shellyv1alpha1.ShellyProfileList
	if err := r.List(ctx, &profiles, client.InNamespace(dev.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	// Bind this run to the original approval, even if a patch refreshes dev.
	start := dev.DeepCopy()
	profile, warns := drift.MatchProfile(&dev, profiles.Items)
	if r.DevicePolicy.NeedsRegistry() {
		// Restore labels even when the old labels select nothing or a
		// profile whose credentials cannot be resolved.
		if err := r.stampEntry(ctx, &dev, gate.entry); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
				err.Error(), nil, dev.Status.MatchedProfile)
		}
		match, _ := drift.MatchProfile(&dev, profiles.Items)
		if !sameApproval(start, &dev) || match != profile {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}
	if profile == nil {
		reason, msg := shellyv1alpha1.ReasonNoProfile, "no ShellyProfile matches this device"
		if dev.Spec.ProfileRef != "" {
			reason = shellyv1alpha1.ReasonProfileNotFound
			msg = fmt.Sprintf("spec.profileRef %q not found", dev.Spec.ProfileRef)
		}
		if len(warns) > 0 {
			msg += " (" + strings.Join(warns, "; ") + ")"
		}
		return r.finish(ctx, &dev, metav1.ConditionUnknown, reason, msg, nil, "")
	}

	check := r.sendCheck(start, &gate)
	secrets := r.Reader
	if r.DevicePolicy.NeedsRegistry() {
		secrets = checkedReader{Reader: r.Reader, check: check}
	}
	password, credErr := fleet.ResolveDevicePassword(ctx, secrets, &dev, profile.Spec.Config.Auth, r.DevicePolicy)
	if credErr != nil {
		return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonCredentialsError,
			credErr.Error(), nil, profile.Name)
	}

	wifiPw, wifiErr := fleet.ResolveWifiPasswords(ctx, secrets, dev.Namespace, profile.Spec.Config.Wifi)
	if wifiErr != nil {
		return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonCredentialsError,
			wifiErr.Error(), nil, profile.Name)
	}

	desiredName, nameErr := fleet.ResolveName(ctx, r.Reader, &dev, r.NameMapName, r.RegistryName)
	if nameErr != nil {
		return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
			nameErr.Error(), nil, profile.Name)
	}
	warns = appendProfileWarnings(profile, desiredName, warns)

	if !r.DevicePolicy.NeedsRegistry() {
		if err := r.stampRegistry(ctx, &dev); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			return r.finish(ctx, &dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
				err.Error(), nil, profile.Name)
		}
		if !sameApproval(start, &dev) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}

	ctx = shelly.WithSendCheck(ctx, check)
	return r.reconcileProfile(ctx, &dev, start, key, profile, password, wifiPw, desiredName, warns, inventoryStart)
}

func (r *ShellyDeviceReconciler) reconcileProfile(
	ctx context.Context, dev, start *shellyv1alpha1.ShellyDevice, key deviceKey,
	profile *shellyv1alpha1.ShellyProfile, password string, wifiPw fleet.WifiPasswords,
	desiredName string, warns []string, inventoryStart inventoryTarget,
) (ctrl.Result, error) {
	c := r.deviceClient(key, start.Spec.Approval.DeviceID, password)
	defer r.retireInvalid(ctx, start, c)
	hadAuth := shellyv1alpha1.AuthRequired(&start.Status)
	actual, err := r.readConfig(ctx, dev, c, hadAuth)
	if err != nil {
		return r.configFailure(ctx, dev, c, password, profile.Name, err)
	}
	hadAuth = c.RequiresAuth()

	// Pending-firmware and pending-restart visibility, taken on the client
	// (and nonce) we already hold. The discovery sweeper cannot do this:
	// Sys.GetStatus goes through POST /rpc and it has no credentials, so on
	// an auth-enabled device its read could only 401.
	sys := r.stampSysStatus(ctx, c, dev)

	// Firmware first, independent of config convergence: a device whose
	// config will not converge (NotConverging damping returns early below)
	// still gets its update, and that update may be the fix. Once a request
	// is out, send nothing else this cycle -- the device may be flashing.
	if r.updateIfAvailable(ctx, c, dev, profile, sys) {
		return ctrl.Result{RequeueAfter: updateSettle}, nil
	}

	desired := drift.Render(profile.Spec.Config, desiredName, actual)
	findings, err := drift.Diff(desired, actual)
	if err != nil {
		return r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
			fmt.Sprintf("parsing device config: %v", err), nil, profile.Name)
	}
	findings = appendAuthFinding(profile, findings, hadAuth)
	findings, err = appendFirmwareFindings(ctx, c, profile, findings)
	if err != nil {
		return r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
			fmt.Sprintf("fetching schedule jobs: %v", err), nil, profile.Name)
	}
	findings, err = appendScheduleFindings(ctx, c, profile, findings)
	if err != nil {
		return r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
			fmt.Sprintf("fetching schedule jobs for schedule section: %v", err), nil, profile.Name)
	}

	if profile.Spec.Mode == shellyv1alpha1.ModeEnforce && len(findings) > 0 && !dev.Spec.Paused { // defense-in-depth; paused returns earlier
		var enforceResult ctrl.Result
		var enforceErr error
		var done bool
		findings, enforceResult, enforceErr, done = r.runEnforce(ctx, c, dev, key.addr, hadAuth, profile, desired, desiredName, password, wifiPw, findings, warns)
		if done {
			return enforceResult, enforceErr
		}
	}

	// A reboot attempt ends device communication for this cycle. Give it
	// priority over optional reads, including when the reply is uncertain.
	var counts inventoryCounts
	if !r.rebootIfRequested(ctx, c, dev, profile, sys.restartRequired, sys.fresh) {
		counts = readInventory(ctx, c, inventoryStart, r.inventoryTarget(dev))
	}

	if len(findings) == 0 {
		return r.finishWithInventory(ctx, dev, counts, metav1.ConditionTrue, shellyv1alpha1.ReasonInSync,
			withWarnings(fmt.Sprintf("configuration matches profile %s", profile.Name), warns), nil, profile.Name)
	}
	return r.finishWithInventory(ctx, dev, counts, metav1.ConditionFalse, shellyv1alpha1.ReasonDrifted,
		withWarnings(drift.Summarize(findings), warns), findings, profile.Name)
}

// appendProfileWarnings adds operator-facing warnings about risky but
// valid profile declarations. Warnings never block reconciliation; they
// ride along in the InSync condition message.
func appendProfileWarnings(profile *shellyv1alpha1.ShellyProfile, desiredName string, warns []string) []string {
	if n := profile.Spec.Config.Name; n != nil && n.Managed && desiredName == "" {
		warns = append(warns, "name managed but unresolvable (no displayName or name-map entry)")
	}
	if w := profile.Spec.Config.Wifi; w != nil && w.Sta != nil && w.Sta.SSID != "" && w.Sta1 == nil {
		warns = append(warns, "wifi.sta is managed without a wifi.sta1 fallback; a wrong network can strand devices")
	}
	if w := profile.Spec.Config.Wifi; w != nil && w.Sta != nil && w.Sta.Enable != nil && !*w.Sta.Enable {
		warns = append(warns, "wifi.sta is declared disabled; a device without another enabled network will be stranded")
	}
	return warns
}

// recheckError marks a failure that happened AFTER all device writes
// succeeded (post-apply verification read). It must not be reported as
// ApplyFailed -- the device converged; only the verification failed.
type recheckError struct{ err error }

func (e *recheckError) Error() string { return e.err.Error() }
func (e *recheckError) Unwrap() error { return e.err }

// appendAuthFinding appends an auth pseudo-finding when the profile's desired
// auth-enable state differs from the device's current state. It is used both
// before and after enforcement so the logic is never duplicated.
func appendAuthFinding(profile *shellyv1alpha1.ShellyProfile, fs []drift.Finding, authNow bool) []drift.Finding {
	if a := profile.Spec.Config.Auth; a != nil && a.Enable != nil && *a.Enable != authNow {
		return append(fs, drift.Finding{Section: sectionAuth, Path: "enable", Want: *a.Enable, Have: authNow})
	}
	return fs
}

// runEnforce is the enforcement gate inside Reconcile. It handles damping,
// delegates to enforceAndRecheck, and detects non-convergence. It returns the
// (possibly updated) findings, a terminal ctrl.Result, any status-patch error,
// and done=true when Reconcile should return immediately; done=false means
// enforcement completed normally and the caller should continue with the
// (possibly updated) findings.
func (r *ShellyDeviceReconciler) runEnforce(
	ctx context.Context, c *shelly.Client, dev *shellyv1alpha1.ShellyDevice, addr string, hadAuth bool,
	profile *shellyv1alpha1.ShellyProfile, desired map[string]map[string]any,
	desiredName, password string, wifiPw fleet.WifiPasswords, findings []drift.Finding, warns []string,
) ([]drift.Finding, ctrl.Result, error, bool) {
	// Damping: if the previous cycle already wrote these exact sections and
	// values and they came back unchanged, don't rewrite device flash every
	// cycle. The comparison is against the full drift summary stored in the
	// condition message -- any changed want/have value re-arms enforcement
	// even when the drifted section set is identical. Note: Summarize lists
	// at most 5 findings, so changes only beyond the 5th finding may not
	// re-arm (acceptable).
	if prev := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionInSync); prev != nil &&
		prev.Reason == shellyv1alpha1.ReasonNotConverging &&
		prev.Message == withWarnings(drift.Summarize(findings), warns) {
		res, err := r.finish(ctx, dev, metav1.ConditionFalse, shellyv1alpha1.ReasonNotConverging,
			withWarnings(drift.Summarize(findings), warns), findings, profile.Name)
		return findings, res, err, true
	}

	var applyErr error
	var applied []string
	findings, applied, applyErr = r.enforceAndRecheck(ctx, c, dev, profile, desired, desiredName, password, wifiPw, findings, hadAuth)
	if applyErr != nil {
		if _, ok := errors.AsType[*recheckError](applyErr); ok {
			// A transport failure can follow a network move. If we received
			// a reply, preserve any validation or device error instead.
			_, transportFailure := errors.AsType[*url.Error](applyErr)
			if transportFailure && !errors.Is(applyErr, errApprovalRead) && slices.Contains(applied, sectionWifi) {
				res, err := r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonWifiApplied,
					withWarnings(fmt.Sprintf("wifi configuration applied; device no longer reachable at %s -- it may have moved networks; discovery will update the address when it reappears (ensure --discovery-cidrs covers the new subnet), then approve the new address", addr), warns), nil, profile.Name)
				return findings, res, err, true
			}
			res, err := r.finish(ctx, dev, metav1.ConditionUnknown, shellyv1alpha1.ReasonConfigFetchFailed,
				withWarnings(applyErr.Error(), warns), nil, profile.Name)
			return findings, res, err, true
		}
		res, err := r.finish(ctx, dev, metav1.ConditionFalse, shellyv1alpha1.ReasonApplyFailed,
			withWarnings(fmt.Sprintf("enforcing drifted config: %v", applyErr), warns), findings, profile.Name)
		return findings, res, err, true
	}
	// Detect non-convergence: any post-recheck finding whose section was
	// just written means the device reverted or clamped our write.
	for _, f := range findings {
		if slices.Contains(applied, f.Section) {
			if r.Recorder != nil {
				r.Recorder.Event(dev, corev1.EventTypeWarning, "EnforcementNotConverging",
					"device still reports drift in sections that were just written")
			}
			res, err := r.finish(ctx, dev, metav1.ConditionFalse, shellyv1alpha1.ReasonNotConverging,
				withWarnings(drift.Summarize(findings), warns), findings, profile.Name)
			return findings, res, err, true
		}
	}
	return findings, ctrl.Result{}, nil, false
}

// enforceAndRecheck applies all drifted sections to the device and then
// re-fetches config to verify the apply succeeded. It returns the updated
// findings, the sections that were written,
// and any apply/recheck error.
func (r *ShellyDeviceReconciler) enforceAndRecheck(
	ctx context.Context, c *shelly.Client, dev *shellyv1alpha1.ShellyDevice,
	profile *shellyv1alpha1.ShellyProfile, desired map[string]map[string]any,
	desiredName, password string, wifiPw fleet.WifiPasswords, findings []drift.Finding, authNow bool,
) ([]drift.Finding, []string, error) {
	res, applyErr := r.applyFindings(ctx, c, dev, desired, findings, authEnableOf(profile), firmwareEnableOf(profile), password, wifiPw, profile)
	if len(res.applied) > 0 && r.Recorder != nil {
		r.Recorder.Event(dev, corev1.EventTypeNormal, "DriftCorrected",
			fmt.Sprintf("applied sections: %s", strings.Join(res.applied, ", ")))
	}
	if res.restartRequired && r.Recorder != nil {
		r.Recorder.Event(dev, corev1.EventTypeNormal, "RestartRequired",
			"a configuration change requires a device restart to take effect")
	}
	if applyErr != nil {
		return findings, res.applied, applyErr
	}
	if slices.Contains(res.applied, sectionAuth) {
		authNow = dev.Status.AuthEnabled
	}
	// Reuse the original identity even if a status patch refreshed dev.
	actual, err := c.GetConfig(ctx)
	if err != nil {
		return nil, res.applied, &recheckError{err: fmt.Errorf("re-checking after enforcement: %w", err)}
	}
	desired = drift.Render(profile.Spec.Config, desiredName, actual)
	findings, err = drift.Diff(desired, actual)
	if err != nil {
		return nil, res.applied, &recheckError{err: fmt.Errorf("parsing device config after enforcement: %w", err)}
	}
	findings = appendAuthFinding(profile, findings, authNow)
	findings, err = appendFirmwareFindings(ctx, c, profile, findings)
	if err != nil {
		return nil, res.applied, &recheckError{err: fmt.Errorf("re-checking schedule jobs after enforcement: %w", err)}
	}
	findings, err = appendScheduleFindings(ctx, c, profile, findings)
	if err != nil {
		return nil, res.applied, &recheckError{err: fmt.Errorf("re-checking schedule section jobs after enforcement: %w", err)}
	}
	return findings, res.applied, nil
}

func (r *ShellyDeviceReconciler) inventoryTarget(dev *shellyv1alpha1.ShellyDevice) inventoryTarget {
	if r.InventoryApproved == nil || !dev.Status.Online || !dev.Status.AuthEnabled ||
		dev.Spec.Paused || !r.InventoryApproved(dev) {
		return inventoryTarget{}
	}
	return inventoryTarget{address: dev.Status.Address, generation: dev.Generation}
}

func (r *ShellyDeviceReconciler) setInventory(dev *shellyv1alpha1.ShellyDevice, counts inventoryCounts) {
	if r.InventoryApproved == nil {
		meta.RemoveStatusCondition(&dev.Status.Conditions, inventoryCondition)
		return
	}
	status, reason := metav1.ConditionTrue, "ListsRead"
	if counts.scripts == nil || counts.hooks == nil {
		status, reason = metav1.ConditionUnknown, "Incomplete"
	}
	meta.SetStatusCondition(&dev.Status.Conditions, metav1.Condition{
		Type:               inventoryCondition,
		Status:             status,
		Reason:             reason,
		Message:            "scripts=" + countText(counts.scripts) + " webhooks=" + countText(counts.hooks),
		ObservedGeneration: dev.Generation,
	})
}

// finish records the reconcile outcome on status, emits an Event when the
// condition transitions, and schedules the next check.
func (r *ShellyDeviceReconciler) finish(ctx context.Context, dev *shellyv1alpha1.ShellyDevice,
	status metav1.ConditionStatus, reason, message string, findings []drift.Finding, matchedProfile string) (ctrl.Result, error) {
	return r.finishWithInventory(ctx, dev, inventoryCounts{}, status, reason, message, findings, matchedProfile)
}

func (r *ShellyDeviceReconciler) finishWithInventory(ctx context.Context, dev *shellyv1alpha1.ShellyDevice,
	counts inventoryCounts, status metav1.ConditionStatus, reason, message string,
	findings []drift.Finding, matchedProfile string) (ctrl.Result, error) {

	base := dev.DeepCopy()
	prev := meta.FindStatusCondition(base.Status.Conditions, shellyv1alpha1.ConditionInSync)
	r.setInventory(dev, counts)
	dev.Status.MatchedProfile = matchedProfile
	dev.Status.DriftedSections = drift.Sections(findings)
	meta.SetStatusCondition(&dev.Status.Conditions, metav1.Condition{
		Type:               shellyv1alpha1.ConditionInSync,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: dev.Generation,
	})
	// Merge patches replace the conditions list. Do not overwrite a newer
	// enrollment condition recorded by discovery.
	patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, dev, patch); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	if r.Recorder != nil && (prev == nil || prev.Status != status || prev.Reason != reason) {
		etype := corev1.EventTypeNormal
		if status == metav1.ConditionFalse {
			etype = corev1.EventTypeWarning
		}
		r.Recorder.Event(dev, etype, reason, message)
	}
	return ctrl.Result{RequeueAfter: r.jitter()}, nil
}

// rpcHTTPClient bounds all device HTTP, including probes. r.HTTP may be
// nil in production wiring; falling back to http.DefaultClient would mean
// an unbounded read against flaky IoT hardware can wedge a worker.
var defaultRPCHTTP = shelly.NewHTTPClient(10 * time.Second)

func (r *ShellyDeviceReconciler) rpcHTTPClient() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	return defaultRPCHTTP
}

// Reuse a nonce across steady-state reads for the same device. Firmware
// has a small nonce table, so creating a new session each cycle is costly.
func (r *ShellyDeviceReconciler) deviceClient(key deviceKey, deviceID, password string) *shelly.Client {
	r.clientMu.Lock()
	defer r.clientMu.Unlock()
	if e := r.clients[key]; e != nil && e.deviceID == deviceID && e.password == password && !e.client.Invalid() {
		return e.client
	}
	c := shelly.NewDeviceClient(key.addr, key.object.Name, deviceID, password, r.rpcHTTPClient())
	if r.clients == nil {
		r.clients = make(map[deviceKey]*deviceClientEntry)
	}
	r.clients[key] = &deviceClientEntry{deviceID: deviceID, password: password, client: c}
	return c
}

func (r *ShellyDeviceReconciler) pruneClients(object client.ObjectKey, keep *deviceKey) {
	r.clientMu.Lock()
	defer r.clientMu.Unlock()
	for key := range r.clients {
		if key.object == object && (keep == nil || key != *keep) {
			delete(r.clients, key)
		}
	}
}

func (r *ShellyDeviceReconciler) dropClient(c *shelly.Client) {
	r.clientMu.Lock()
	defer r.clientMu.Unlock()
	for key, e := range r.clients {
		if e.client == c {
			delete(r.clients, key)
		}
	}
}

// Includes best-effort status calls and the post-write recheck. Re-read
// before changing online state and let concurrent discovery updates win.
func (r *ShellyDeviceReconciler) retireInvalid(ctx context.Context, start *shellyv1alpha1.ShellyDevice, c *shelly.Client) {
	if !c.Invalid() {
		return
	}
	r.dropClient(c)
	if !c.IdentityChanged() {
		return
	}
	current, err := r.currentDevice(ctx, start)
	if err != nil {
		if !apierrors.IsNotFound(err) && !errors.Is(err, fleet.ErrOtherDevice) {
			logf.FromContext(ctx).Error(err, "Reading device after identity change")
		}
		return
	}
	current.Status.Online = false
	if err := r.Status().Update(ctx, current); err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
		logf.FromContext(ctx).Error(err, "Recording changed device identity")
	}
}

// registryOwnedLabels lists the label keys on dev that the registry owns and
// may therefore delete when it stops declaring them: the two fixed semantic
// keys, plus anything under LabelRegistryPrefix.
//
// It deliberately never returns a discovery label (app/model/gen). Those share
// the shelly.thirdimpact.io/ namespace with room/appliance, so a prefix sweep
// over that namespace would delete them and break every profile selector --
// which is why the free-form labels get their own prefix.
func registryOwnedLabels(dev *shellyv1alpha1.ShellyDevice) []string {
	owned := []string{shellyv1alpha1.LabelRoom, shellyv1alpha1.LabelAppliance}
	for k := range dev.Labels {
		if strings.HasPrefix(k, shellyv1alpha1.LabelRegistryPrefix) {
			owned = append(owned, k)
		}
	}
	return owned
}

// stampSysStatus refreshes the two status fields that come from the device's
// Sys.GetStatus rather than from its config: availableFirmware (stable only;
// beta is ignored) and restartRequired.
//
// Both ride ONE call, which the reconcile already had to make -- adding
// restartRequired costs no extra device RPC, which matters on firmware that
// answers 429 under load. Best-effort: a failed read keeps the previously
// recorded values, and it writes only when something actually changed, so a
// steady-state fleet costs no API traffic. Called with the reconcile's
// authenticated client so it rides the nonce already in hand.
//
// Returns THIS cycle's read (restartRequired, availableFirmware) plus whether
// that read actually succeeded. rebootIfRequested must gate on the
// latter rather than on dev.Status.RestartRequired: that field can still
// hold a stale value here even on a successful read, because a failed
// Status().Patch below rolls it back to the pre-read (base) value to keep
// the in-memory object consistent with what is actually persisted.
func (r *ShellyDeviceReconciler) stampSysStatus(ctx context.Context, c *shelly.Client, dev *shellyv1alpha1.ShellyDevice) sysRead {
	st, err := c.GetSysStatus(ctx)
	if err != nil {
		return sysRead{}
	}
	wantFW := ""
	if st.AvailableUpdates.Stable != nil {
		wantFW = stableVersion(st.AvailableUpdates.Stable.Version)
	}
	read := sysRead{restartRequired: st.RestartRequired, availableFirmware: wantFW, fresh: true}
	if dev.Status.AvailableFirmware == wantFW && dev.Status.RestartRequired == st.RestartRequired {
		return read
	}
	base := dev.DeepCopy()
	dev.Status.AvailableFirmware = wantFW
	dev.Status.RestartRequired = st.RestartRequired
	if err := r.Status().Patch(ctx, dev, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		// Best-effort: keep the object consistent and retry next reconcile.
		dev.Status.AvailableFirmware = base.Status.AvailableFirmware
		dev.Status.RestartRequired = base.Status.RestartRequired
	}
	return read
}

// sysRead is one cycle's Sys.GetStatus result. fresh is false when the read
// failed, in which case the other fields are zero and must not be acted on.
type sysRead struct {
	restartRequired   bool
	availableFirmware string
	fresh             bool
}

// rebootIfRequested reboots the device when it is asking for a restart and the
// matched profile has opted in. It runs AFTER enforcement so a single reconcile
// can write a restart-requiring setting and then make it live.
//
// Deliberately narrow. It reboots only when the device itself reports
// restartRequired, only in enforce mode, and only on an opted-in profile -- a
// reboot is a physical act on someone's load, so nothing here should ever fire
// on a profile that merely observes. status.restartRequired is cleared
// optimistically so the next reconcile re-reads the truth from the device.
//
// restartRequired and sysStatusFresh come from THIS cycle's stampSysStatus
// call, not from dev.Status.RestartRequired: that field can be a value
// carried over from a prior reconcile (a failed Sys.GetStatus this cycle) or
// rolled back after a failed status patch, and treating either as current
// risks an unnecessary reboot on a transient failure. Skip whenever the read
// did not demonstrably succeed this cycle. The result is true whenever a
// reboot was attempted, even if the device did not acknowledge it.
func (r *ShellyDeviceReconciler) rebootIfRequested(
	ctx context.Context, c *shelly.Client, dev *shellyv1alpha1.ShellyDevice, profile *shellyv1alpha1.ShellyProfile,
	restartRequired, sysStatusFresh bool,
) bool {
	if profile == nil || !profile.Spec.RebootWhenRequired || profile.Spec.Mode != shellyv1alpha1.ModeEnforce {
		return false
	}
	if !sysStatusFresh || !restartRequired {
		return false
	}
	ok, err := withinRebootWindow(time.Now(), profile.Spec.RebootWindow)
	if err != nil {
		// A malformed window must never degrade to "reboot any time" -- that
		// would turn a typo into unattended power cycling at an arbitrary
		// hour. Surface it and leave the device alone.
		if r.Recorder != nil {
			r.Recorder.Event(dev, corev1.EventTypeWarning, "RebootWindowInvalid",
				fmt.Sprintf("not rebooting: %v", err))
		}
		return false
	}
	if !ok {
		return false
	}
	if err := c.Reboot(ctx); err != nil {
		// The device drops the connection as it restarts, so a transport
		// error here often means the reboot DID happen. Record it and let
		// the next reconcile read the device's own flag rather than guess.
		if r.Recorder != nil {
			r.Recorder.Event(dev, corev1.EventTypeWarning, "RebootFailed",
				fmt.Sprintf("reboot requested but the call did not complete cleanly: %v", err))
		}
		return true
	}
	if r.Recorder != nil {
		r.Recorder.Event(dev, corev1.EventTypeNormal, "Rebooted",
			"rebooted to apply a setting the device reported as needing a restart")
	}
	base := dev.DeepCopy()
	dev.Status.RestartRequired = false
	if err := r.Status().Patch(ctx, dev, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		dev.Status.RestartRequired = base.Status.RestartRequired
	}
	return true
}

// withWarnings appends non-fatal warnings to a condition message.
func withWarnings(msg string, warns []string) string {
	if len(warns) == 0 {
		return msg
	}
	return msg + " (warnings: " + strings.Join(warns, "; ") + ")"
}

// authEnableOf returns the profile's desired auth state (nil = unmanaged).
func authEnableOf(p *shellyv1alpha1.ShellyProfile) *bool {
	if p.Spec.Config.Auth == nil {
		return nil
	}
	return p.Spec.Config.Auth.Enable
}

// stampRegistry reads the registry ConfigMap entry for dev and ensures the
// device object carries the matching room/appliance labels and note
// annotation. It merges carefully -- never clobbering discovery's model/app
// labels or any other pre-existing labels. A conflict ends this cycle
// so the next reconcile can start from the new record.
func (r *ShellyDeviceReconciler) stampRegistry(ctx context.Context, dev *shellyv1alpha1.ShellyDevice) error {
	entry, err := fleet.ResolveRegistry(ctx, r.Reader, dev, r.RegistryName)
	if err != nil {
		return fmt.Errorf("reading registry: %w", err)
	}

	return r.stampEntry(ctx, dev, entry)
}

func (r *ShellyDeviceReconciler) stampEntry(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, entry fleet.RegistryEntry) error {
	want := map[string]string{}
	if entry.Room != "" {
		want[shellyv1alpha1.LabelRoom] = fleet.SanitizeLabel(entry.Room)
	}
	if entry.Type != "" {
		want[shellyv1alpha1.LabelAppliance] = fleet.SanitizeLabel(entry.Type)
	}
	for k, v := range entry.Labels {
		key := shellyv1alpha1.LabelRegistryPrefix + k
		// A malformed key would make every Patch fail and wedge the device,
		// so skip it rather than take the whole reconcile down for a typo.
		if errs := validation.IsQualifiedName(key); len(errs) > 0 {
			continue
		}
		want[key] = fleet.SanitizeLabel(v)
	}

	wantAnnotations := map[string]string{}
	if entry.Note != "" {
		wantAnnotations[shellyv1alpha1.AnnotationNote] = entry.Note
	}

	// Determine whether any change is required.
	changed := false
	for k, v := range want {
		if dev.Labels[k] != v {
			changed = true
			break
		}
	}
	// Check for labels that should be removed (registry cleared them). The
	// existence check matters: registryOwnedLabels always offers room and
	// appliance, so without it a device the registry never labelled would
	// look "changed" on every reconcile and be patched forever.
	if !changed {
		for _, k := range registryOwnedLabels(dev) {
			if _, inWant := want[k]; inWant {
				continue
			}
			if _, exists := dev.Labels[k]; exists {
				changed = true
				break
			}
		}
	}
	if !changed {
		for k, v := range wantAnnotations {
			if dev.Annotations[k] != v {
				changed = true
				break
			}
		}
	}
	if !changed {
		// Check for annotation that should be removed.
		if _, inWant := wantAnnotations[shellyv1alpha1.AnnotationNote]; !inWant {
			if _, exists := dev.Annotations[shellyv1alpha1.AnnotationNote]; exists {
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}

	base := dev.DeepCopy()

	// Apply desired labels (merge, never clobber existing ones not in our set).
	if dev.Labels == nil {
		dev.Labels = map[string]string{}
	}
	maps.Copy(dev.Labels, want)
	// Remove labels the registry no longer provides.
	for _, k := range registryOwnedLabels(dev) {
		if _, inWant := want[k]; !inWant {
			delete(dev.Labels, k)
		}
	}

	// Apply desired annotations.
	if dev.Annotations == nil {
		dev.Annotations = map[string]string{}
	}
	maps.Copy(dev.Annotations, wantAnnotations)
	if _, inWant := wantAnnotations[shellyv1alpha1.AnnotationNote]; !inWant {
		delete(dev.Annotations, shellyv1alpha1.AnnotationNote)
	}

	if err := r.Patch(ctx, dev, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("stamping registry labels: %w", err)
	}
	return nil
}

func (r *ShellyDeviceReconciler) interval() time.Duration {
	if r.Interval <= 0 {
		return 5 * time.Minute
	}
	return r.Interval
}

// jitter spreads requeues +/-10% so 46 devices don't thunder in lockstep.
func (r *ShellyDeviceReconciler) jitter() time.Duration {
	d := r.interval()
	return time.Duration(float64(d) * (0.9 + 0.2*rand.Float64()))
}

// SetupWithManager wires the controller: reconciles on device changes (only
// when spec/labels or consumed status fields change, so discovery lastSeen
// sweeps do not re-trigger reconciles) and re-enqueues every device in the
// namespace when any profile changes. Name-map ConfigMap changes are NOT
// watched (that would cache every ConfigMap in the cluster); they propagate
// within one requeue interval.
func (r *ShellyDeviceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mapAll := func(ctx context.Context, obj client.Object) []ctrl.Request {
		var devs shellyv1alpha1.ShellyDeviceList
		if err := r.List(ctx, &devs, client.InNamespace(obj.GetNamespace())); err != nil {
			return nil
		}
		reqs := make([]ctrl.Request, 0, len(devs.Items))
		for i := range devs.Items {
			reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&devs.Items[i])})
		}
		return reqs
	}
	devChanged := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldDev, ok1 := e.ObjectOld.(*shellyv1alpha1.ShellyDevice)
			newDev, ok2 := e.ObjectNew.(*shellyv1alpha1.ShellyDevice)
			if !ok1 || !ok2 {
				return true
			}
			if oldDev.Generation != newDev.Generation || !maps.Equal(oldDev.Labels, newDev.Labels) {
				return true
			}
			// Only the status fields this controller consumes; lastSeen
			// refreshes from the sweeper must not re-trigger reconciles.
			return oldDev.Status.Online != newDev.Status.Online ||
				shellyv1alpha1.DiscoveryReady(oldDev) != shellyv1alpha1.DiscoveryReady(newDev) ||
				oldDev.Status.Address != newDev.Status.Address ||
				oldDev.Status.DeviceID != newDev.Status.DeviceID ||
				oldDev.Status.AuthEnabled != newDev.Status.AuthEnabled ||
				// A new firmware version is how an operator-started update
				// ends; reconcile at once instead of waiting out the settle.
				oldDev.Status.Firmware != newDev.Status.Firmware
		},
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&shellyv1alpha1.ShellyDevice{}, builder.WithPredicates(devChanged)).
		Watches(&shellyv1alpha1.ShellyProfile{}, handler.EnqueueRequestsFromMapFunc(mapAll)).
		WithOptions(deviceControllerOptions()).
		Named("shellydevice").
		Complete(r)
}

func deviceControllerOptions() ctrlcontroller.Options {
	return ctrlcontroller.Options{MaxConcurrentReconciles: 4, ReconciliationTimeout: reconcileTimeout}
}
