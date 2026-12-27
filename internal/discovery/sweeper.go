package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

// maxNewDevicesPerSweep is how many ShellyDevices one sweep may create. It is
// more than the 254 hosts of a /24, so the first sweep of a home or
// small-office network records every device. What is left over waits for the
// next sweep.
const maxNewDevicesPerSweep = 256

// maxDevices is how many ShellyDevices may exist before discovery stops
// creating them. It is four full /24 networks of nothing but Shelly devices, a
// quarter of what one sweep can probe (maxSweepHosts). Devices that already
// have an object are updated whatever their number.
const maxDevices = 1024

// +kubebuilder:rbac:groups=shelly.thirdimpact.io,resources=shellydevices,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=shelly.thirdimpact.io,resources=shellydevices/status,verbs=get;update;patch

// Sweeper periodically probes the configured subnets and records results
// as ShellyDevice objects. It is a manager.Runnable, not a Reconciler:
// the source of truth is the network, so there is nothing to watch.
type Sweeper struct {
	Client    client.Client
	Reader    client.Reader // direct API reader for current device state
	Recorder  record.EventRecorder
	Namespace string

	CIDRs      []string // IPv4 CIDRs to sweep
	ExtraHosts []string // extra host[:port] targets (tests, one-offs)

	Interval     time.Duration // between sweeps; default 5m
	ProbeTimeout time.Duration // per-probe HTTP timeout; default 3s
	Concurrency  int           // concurrent probes; default 32
	OfflineAfter time.Duration // mark offline when unseen this long; default 3*Interval

	// Limits on created objects; init sets maxNewDevicesPerSweep and
	// maxDevices. Tests set smaller ones.
	newPerSweep int
	total       int

	hc *http.Client
	// targets is computed once at first use; changing CIDRs requires a restart (flag-driven config restarts the pod anyway).
	targets []string
}

// NeedLeaderElection ensures only the elected leader sweeps.
func (s *Sweeper) NeedLeaderElection() bool { return true }

// Start runs sweeps until ctx is cancelled. Implements manager.Runnable.
func (s *Sweeper) Start(ctx context.Context) error {
	if err := s.init(); err != nil {
		return err
	}
	log := logf.FromContext(ctx).WithName("discovery")
	log.Info("starting sweeper", "targets", len(s.targets), "interval", s.Interval.String())
	ticker := time.NewTicker(s.Interval)
	defer ticker.Stop()
	for {
		if err := s.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error(err, "sweep finished with errors")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (s *Sweeper) init() error {
	if s.Reader == nil {
		s.Reader = s.Client
	}
	if s.Interval <= 0 {
		s.Interval = 5 * time.Minute
	}
	if s.ProbeTimeout <= 0 {
		s.ProbeTimeout = 3 * time.Second
	}
	if s.Concurrency <= 0 {
		s.Concurrency = defaultProbeConcurrency
	}
	if s.OfflineAfter <= 0 {
		s.OfflineAfter = 3 * s.Interval
	}
	if s.OfflineAfter < time.Second {
		// metav1.Time has one-second wire precision; a sub-second window
		// would let a sweep mark devices it just refreshed offline.
		s.OfflineAfter = time.Second
	}
	if s.newPerSweep <= 0 {
		s.newPerSweep = maxNewDevicesPerSweep
	}
	if s.total <= 0 {
		s.total = maxDevices
	}
	if s.hc == nil {
		s.hc = shelly.NewHTTPClient(s.ProbeTimeout)
	}
	if s.targets == nil {
		hosts, err := ExpandCIDRs(s.CIDRs)
		if err != nil {
			return err
		}
		// CIDRs may overlap. Probe each address once, so that two answers
		// always come from two addresses.
		targets := slices.Concat(hosts, s.ExtraHosts)
		slices.Sort(targets)
		s.targets = slices.Compact(targets)
	}
	return nil
}

// RunOnce performs a single sweep: probe all targets, upsert answers,
// mark devices offline that lost their address to another device or were not
// seen for long. Per-device errors are joined, not fatal -- one bad device
// must not stop the sweep. A MAC that several hosts report and a limit on new
// objects that was reached are errors too, so Start logs them.
// Not safe to call concurrently with Start.
func (s *Sweeper) RunOnce(ctx context.Context) error {
	if err := s.init(); err != nil {
		return err
	}
	now := time.Now()
	found := probeAll(ctx, s.hc, s.targets, s.Concurrency)
	if ctx.Err() != nil {
		return ctx.Err() // shutting down: don't upsert partial results
	}
	var errs []error
	if err := s.record(ctx, now, found); err != nil {
		errs = append(errs, err)
	}
	if err := markStale(ctx, s.Client, s.Namespace, now.Add(-s.OfflineAfter)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// creationBudget counts successful creates even if the later status write fails.
type creationBudget struct {
	client.Client
	known, total, perSweep        int
	created, overSweep, overTotal int
}

var errCreationLimit = errors.New("discovery: creation limit reached")

func (b *creationBudget) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if b.known+b.created >= b.total {
		b.overTotal++
		return errCreationLimit
	}
	if b.created >= b.perSweep {
		b.overSweep++
		return errCreationLimit
	}
	if err := b.Client.Create(ctx, obj, opts...); err != nil {
		return err
	}
	b.created++
	return nil
}

// record writes the answers of one sweep to the ShellyDevice objects. The
// result does not depend on the order of found, which is the order in which
// the probes completed.
func (s *Sweeper) record(ctx context.Context, now time.Time, found []Found) error {
	// The limit is far above maxDevices, so it cuts the list short only in a
	// namespace that no longer gets new objects anyway.
	var known shellyv1alpha1.ShellyDeviceList
	if err := s.Reader.List(ctx, &known, client.InNamespace(s.Namespace), client.Limit(maxSweepHosts)); err != nil {
		return fmt.Errorf("discovery: list devices: %w", err)
	}

	var errs []error
	budget := &creationBudget{Client: s.Client, known: len(known.Items), total: s.total, perSweep: s.newPerSweep}
	updated := make(map[string]string, len(found)) // object name -> address
	names, claims := groupByDevice(found)
	for _, name := range names {
		var dev shellyv1alpha1.ShellyDevice
		err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: name}, &dev)
		if client.IgnoreNotFound(err) != nil {
			errs = append(errs, fmt.Errorf("discovery: get %s: %w", name, err))
			continue
		}
		isNew := err != nil

		f, conflict := settle(name, dev.Status.Address, claims[name])
		if conflict != nil {
			s.warnConflict(&dev, isNew)
			errs = append(errs, conflict)
		}
		if f == nil {
			if !isNew && markAmbiguous(&dev) {
				if err := s.Client.Status().Update(ctx, &dev); err != nil {
					errs = append(errs, fmt.Errorf("discovery: record multiple claims for %s: %w", name, err))
				}
			}
			continue
		}
		if err := applyDevice(ctx, budget, s.Namespace, now, *f, conflict == nil); err != nil {
			if !errors.Is(err, errCreationLimit) {
				errs = append(errs, err)
			}
			continue
		}
		updated[name] = f.Host
	}
	if budget.overTotal > 0 {
		errs = append(errs, fmt.Errorf(
			"discovery: limit of %d devices reached: %d new devices not recorded", s.total, budget.overTotal))
	}
	if budget.overSweep > 0 {
		errs = append(errs, fmt.Errorf(
			"discovery: limit of %d new devices per sweep reached: %d left for the next sweep", s.newPerSweep, budget.overSweep))
	}
	live := struct {
		client.Reader
		client.StatusClient
	}{s.Reader, s.Client}
	if err := markDisplaced(ctx, live, known.Items, updated, found...); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Emit one fixed-size event per group. Stable messages let the recorder
// aggregate repeats, including new identities without a device object.
func (s *Sweeper) warnConflict(dev *shellyv1alpha1.ShellyDevice, isNew bool) {
	if s.Recorder == nil {
		return
	}
	const reason = shellyv1alpha1.ConditionDiscoveryConflict
	if isNew {
		ns := &corev1.ObjectReference{Kind: "Namespace", APIVersion: "v1", Name: s.Namespace, Namespace: s.Namespace}
		s.Recorder.Event(ns, corev1.EventTypeWarning, reason, "Several addresses reported one new device. Creation deferred.")
		return
	}
	s.Recorder.Event(dev, corev1.EventTypeWarning, reason, "Several addresses reported this device. Keeping its recorded address.")
}

// groupByDevice groups found by the object name of the reported MAC. The
// names are in the order of their first address, and the answers for one name
// are in address order. It sorts found.
func groupByDevice(found []Found) ([]string, map[string][]Found) {
	slices.SortFunc(found, func(a, b Found) int { return strings.Compare(a.Host, b.Host) })
	names := make([]string, 0, len(found))
	claims := make(map[string][]Found, len(found))
	for _, f := range found {
		name := shellyv1alpha1.DeviceObjectName(f.Info.MAC)
		if _, ok := claims[name]; !ok {
			names = append(names, name)
		}
		claims[name] = append(claims[name], f)
	}
	return names, claims
}

// settle picks the answer to record for one device from claims, the answers
// that report its MAC. recorded is the address on the existing object, "" when
// there is none.
//
// A single answer is taken as it is, also at a new address: a device that
// moved (for example in a WiFi migration) no longer answers at its old one.
// With several answers the recorded address wins if it is among them;
// otherwise nothing is recorded (nil) until only one host reports the MAC.
// Several answers always give an error, also when one of them is picked.
func settle(name, recorded string, claims []Found) (*Found, error) {
	if len(claims) == 1 {
		return &claims[0], nil
	}
	hosts := make([]string, 0, len(claims))
	for _, f := range claims {
		hosts = append(hosts, f.Host)
	}
	reported := strings.Join(hosts, ", ")
	if i := slices.Index(hosts, recorded); i >= 0 {
		return &claims[i], fmt.Errorf(
			"discovery: several hosts report the MAC of %s (%s): kept the recorded address %s", name, reported, recorded)
	}
	return nil, fmt.Errorf(
		"discovery: several hosts report the MAC of %s (%s), none at the recorded address %q: not updated", name, reported, recorded)
}

type deviceStatusClient interface {
	client.Reader
	client.StatusClient
}

// markDisplaced flips Online=false on the known devices whose address now
// answers as another device. Include all observations, even when no object
// was saved for the new occupant. LastSeen is preserved. A device
// that was itself updated in this sweep has a fresh address, so it is left
// alone. known was listed before the upserts, so each device about to be
// written is read again and left alone if it moved, went offline or was
// deleted since. On a conflict, check the current object once more.
func markDisplaced(
	ctx context.Context, c deviceStatusClient, known []shellyv1alpha1.ShellyDevice, updated map[string]string,
	observed ...Found,
) error {
	taken := make(map[string]string, len(observed))
	for name, address := range updated {
		taken[address] = name
	}
	for _, f := range observed {
		taken[f.Host] = shellyv1alpha1.DeviceObjectName(f.Info.MAC)
	}
	var errs []error
	for i := range known {
		listed := &known[i]
		if _, ok := updated[listed.Name]; ok || !listed.Status.Online {
			continue
		}
		if occupant, ok := taken[listed.Status.Address]; !ok || occupant == listed.Name {
			continue
		}
		if err := markOwnerOffline(ctx, c, listed); err != nil {
			errs = append(errs, fmt.Errorf("discovery: mark %s offline: %w", listed.Name, err))
		}
	}
	return errors.Join(errs...)
}

func markOwnerOffline(ctx context.Context, c deviceStatusClient, listed *shellyv1alpha1.ShellyDevice) error {
	for attempt := 0; ; attempt++ {
		var dev shellyv1alpha1.ShellyDevice
		if err := c.Get(ctx, client.ObjectKeyFromObject(listed), &dev); err != nil {
			return client.IgnoreNotFound(err)
		}
		if dev.UID != listed.UID || !dev.Status.Online || dev.Status.Address != listed.Status.Address {
			return nil
		}
		dev.Status.Online = false
		err := c.Status().Update(ctx, &dev)
		if attempt > 0 || !apierrors.IsConflict(err) {
			return client.IgnoreNotFound(err)
		}
	}
}
