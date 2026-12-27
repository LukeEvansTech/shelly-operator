package exporterfeed

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

func TestFeedFollowsDevicePolicy(t *testing.T) {
	ns := newNamespace(t)
	const listed, other = "aabbccddee53", "aabbccddee54"
	createFeedDevice(t, ns, listed, "first", true)
	createFeedDevice(t, ns, other, "second", true)
	registry := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shelly-registry"},
		Data:       map[string]string{listed: `{}`},
	}
	if err := k8sClient.Create(t.Context(), registry); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "inventory", RegistryName: registry.Name}

	cm := feedReconcile(t, r, ns)
	if !strings.Contains(cm.Data[dataKey], listed) || !strings.Contains(cm.Data[dataKey], other) {
		t.Errorf("the default policy must not look at the registry: %q", cm.Data[dataKey])
	}

	r.DevicePolicy = fleet.PolicyRegistered
	cm = feedReconcile(t, r, ns)
	if !strings.Contains(cm.Data[dataKey], listed) || strings.Contains(cm.Data[dataKey], other) {
		t.Errorf("want the registered device alone: %q", cm.Data[dataKey])
	}

	registry.Data = map[string]string{listed: "not JSON"}
	if err := k8sClient.Update(t.Context(), registry); err != nil {
		t.Fatal(err)
	}
	if cm = feedReconcile(t, r, ns); !strings.Contains(cm.Data[dataKey], "devices: []") {
		t.Errorf("an invalid entry must not list the device: %q", cm.Data[dataKey])
	}
}

// An unregistered device still counts as an identity seen at its address.
func TestFeedKeepsUnregisteredConflicts(t *testing.T) {
	ns := newNamespace(t)
	const listed, other = "aabbccddee55", "aabbccddee56"
	createFeedDevice(t, ns, listed, "first", true)
	createFeedDevice(t, ns, other, "first", true)
	registry := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shelly-registry"},
		Data:       map[string]string{listed: `{}`},
	}
	if err := k8sClient.Create(t.Context(), registry); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "inventory",
		RegistryName: registry.Name, DevicePolicy: fleet.PolicyRegistered}
	if cm := feedReconcile(t, r, ns); !strings.Contains(cm.Data[dataKey], "devices: []") {
		t.Errorf("want the shared address left out: %q", cm.Data[dataKey])
	}
}

func TestFeedRepeatsOnlyWhenPolicyNeedsRegistry(t *testing.T) {
	ns := newNamespace(t)
	device := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "device"}}
	for _, tc := range []struct {
		name   string
		policy fleet.DevicePolicy
		req    ctrl.Request
		repeat bool
	}{
		{"approved", fleet.PolicyApproved, ctrl.Request{}, false},
		{"registered at startup", fleet.PolicyRegistered, ctrl.Request{}, true},
		{"registered on a device change", fleet.PolicyRegistered, device, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "inventory",
				RegistryName: "shelly-registry", DevicePolicy: tc.policy}
			for range 2 { // creates, then finds it unchanged
				result, err := r.Reconcile(t.Context(), tc.req)
				if err != nil || (result.RequeueAfter > 0) != tc.repeat {
					t.Errorf("requeue after %s, err %v", result.RequeueAfter, err)
				}
			}
		})
	}
}
