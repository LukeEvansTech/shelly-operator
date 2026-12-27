package exporterfeed

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch

// dataKey is the file name shelly_exporter expects to mount.
const dataKey = "config.yaml"

// Reconciler maintains the exporter's device-list ConfigMap from the
// current set of approved online ShellyDevices. It skips the write
// when the rendered inventory is unchanged.
type Reconciler struct {
	client.Client
	// Reader performs the ConfigMap read uncached so the manager's cache
	// never starts a cluster-wide ConfigMap informer (writes stay on the
	// cached client; the repo's name-map/secret reads follow the same
	// convention).
	Reader        client.Reader
	Namespace     string // device namespace (the ConfigMap lives here too)
	ConfigMapName string
	Options       Options

	// RegistryName and DevicePolicy are those of the device controller. When
	// the policy needs a registry entry, only devices with one are listed.
	RegistryName string
	DevicePolicy fleet.DevicePolicy
}

// registryInterval is how often the feed looks at the registry again when the
// device policy needs it. ConfigMap changes are not watched.
const registryInterval = time.Minute

func (r *Reconciler) reader() client.Reader {
	if r.Reader != nil {
		return r.Reader
	}
	return r.Client
}

// Reconcile re-renders the ConfigMap. The request key is ignored: the
// trigger is "some device changed", the unit of work is the whole fleet. Only
// the startup request repeats, so there is one timer and not one per device.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var done ctrl.Result
	if r.DevicePolicy.NeedsRegistry() && req == (ctrl.Request{}) {
		done.RequeueAfter = registryInterval
	}
	var devs shellyv1alpha1.ShellyDeviceList
	if err := r.List(ctx, &devs, client.InNamespace(r.Namespace)); err != nil {
		return ctrl.Result{}, fmt.Errorf("exporterfeed: list devices: %w", err)
	}
	if err := r.dropUnregistered(ctx, devs.Items); err != nil {
		return ctrl.Result{}, fmt.Errorf("exporterfeed: %w", err)
	}
	rendered, err := RenderConfig(devs.Items, r.Options)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("exporterfeed: render: %w", err)
	}

	var cm corev1.ConfigMap
	key := types.NamespacedName{Namespace: r.Namespace, Name: r.ConfigMapName}
	err = r.reader().Get(ctx, key, &cm)
	switch {
	case apierrors.IsNotFound(err):
		cm = corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: r.Namespace,
				Name:      r.ConfigMapName,
				Labels:    map[string]string{"app.kubernetes.io/managed-by": "shelly-operator"},
			},
			Data: map[string]string{dataKey: rendered},
		}
		if err := r.Create(ctx, &cm); err != nil {
			return ctrl.Result{}, fmt.Errorf("exporterfeed: create %s: %w", r.ConfigMapName, err)
		}
		return done, nil
	case err != nil:
		return ctrl.Result{}, fmt.Errorf("exporterfeed: get %s: %w", r.ConfigMapName, err)
	}

	if cm.Data[dataKey] == rendered {
		return done, nil
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[dataKey] = rendered
	if err := r.Update(ctx, &cm); err != nil {
		return ctrl.Result{}, fmt.Errorf("exporterfeed: update %s: %w", r.ConfigMapName, err)
	}
	return done, nil
}

// dropUnregistered clears the approval, in this copy of the list, of each
// device that lacks the registry entry the policy needs. The device stays in
// the list because RenderConfig compares the identities seen at an address.
func (r *Reconciler) dropUnregistered(ctx context.Context, devs []shellyv1alpha1.ShellyDevice) error {
	if !r.DevicePolicy.NeedsRegistry() {
		return nil
	}
	registry, err := fleet.ReadRegistry(ctx, r.reader(), r.Namespace, r.RegistryName)
	if err != nil {
		return err
	}
	for i := range devs {
		if ok, err := registry.Has(devs[i].Name); err != nil || !ok {
			devs[i].Spec.Approval = nil
		}
	}
	return nil
}

func inventoryChanged(oldDev, newDev *shellyv1alpha1.ShellyDevice) bool {
	a, b := oldDev.Spec.Approval, newDev.Spec.Approval
	return oldDev.Status.Online != newDev.Status.Online ||
		oldDev.Status.Address != newDev.Status.Address ||
		oldDev.Status.DeviceID != newDev.Status.DeviceID ||
		shellyv1alpha1.DiscoveryReady(oldDev) != shellyv1alpha1.DiscoveryReady(newDev) ||
		(a == nil) != (b == nil) || (a != nil && b != nil && *a != *b)
}

// enqueueInitialInventory queues a namespace-wide render even when no
// device can trigger one. Workers process the request after cache sync.
func enqueueInitialInventory(_ context.Context, queue workqueue.TypedRateLimitingInterface[ctrl.Request]) error {
	queue.Add(ctrl.Request{})
	return nil
}

// SetupWithManager renders at startup and on lifecycle, approval and
// identity changes (lastSeen refreshes do not re-render). The
// reconcile ignores the request key, so per-device keys just provide
// workqueue coalescing.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	relevant := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldDev, ok1 := e.ObjectOld.(*shellyv1alpha1.ShellyDevice)
			newDev, ok2 := e.ObjectNew.(*shellyv1alpha1.ShellyDevice)
			if !ok1 || !ok2 {
				return false
			}
			return inventoryChanged(oldDev, newDev)
		},
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("exporterfeed").
		For(&shellyv1alpha1.ShellyDevice{}, builder.WithPredicates(relevant)).
		WatchesRawSource(source.Func(enqueueInitialInventory)).
		Complete(r)
}
