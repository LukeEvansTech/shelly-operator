package exporterfeed

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

type unavailableRegistry struct{ client.Reader }

func (r unavailableRegistry) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key.Name == "registry" {
		return errors.New("registry unavailable")
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func TestFeedRequiresOwnKeyAndClearsOnReadFailure(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("e", 12)
	createFeedDevice(t, ns, name, "first", true)
	reg := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "registry"},
		Data:       map[string]string{name: `{}`},
	}
	profile := &shellyv1alpha1.ShellyProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "only"},
		Spec: shellyv1alpha1.ShellyProfileSpec{
			Mode:     shellyv1alpha1.ModeObserve,
			Selector: &metav1.LabelSelector{},
			Config: shellyv1alpha1.ProfileConfig{Auth: &shellyv1alpha1.AuthSection{
				PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "fixture", Key: "shared"},
			}},
		},
	}
	for _, obj := range []client.Object{reg, profile} {
		if err := k8sClient.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "inventory",
		RegistryName: reg.Name, DevicePolicy: fleet.PolicyOwnPassword}
	if cm := feedReconcile(t, r, ns); !strings.Contains(cm.Data[dataKey], "devices: []") {
		t.Fatal("listed device with missing password")
	}
	value := strings.Repeat("x", 12)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "fixture", Labels: map[string]string{fleet.LabelCredential: "true"}},
		StringData: map[string]string{name: value},
	}
	if err := k8sClient.Create(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	cm := feedReconcile(t, r, ns)
	if !strings.Contains(cm.Data[dataKey], name) || strings.Contains(cm.Data[dataKey], value) {
		t.Fatal("expected only device metadata")
	}
	r.Reader = unavailableRegistry{k8sClient}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{}); err == nil {
		t.Fatal("expected registry read error")
	}
	var after corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cm), &after); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after.Data[dataKey], "devices: []") {
		t.Fatal("kept the old list")
	}
}
