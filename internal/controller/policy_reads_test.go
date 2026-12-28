package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

type policyReads struct {
	client.Reader
	registry int
	secrets  int
	after    func()
}

func (r *policyReads) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	err := r.Reader.Get(ctx, key, obj, opts...)
	switch obj.(type) {
	case *corev1.ConfigMap:
		if key.Name == "shelly-registry" {
			r.registry++
		}
	case *corev1.Secret:
		r.secrets++
		if r.after != nil {
			r.after()
		}
	}
	return err
}

func TestDefaultPolicyReadCount(t *testing.T) {
	for _, policy := range []fleet.DevicePolicy{"", fleet.PolicyApproved} {
		ns, name := newNamespace(t), strings.Repeat("a", 12)
		fake := &shellytest.Device{ID: name, MAC: name, Gen: 2}
		srv := shellytest.New(fake)
		t.Cleanup(srv.Close)
		createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
		createEnforceProfile(t, ns, enrollingConfig())
		createPasswordSecret(t, ns, strings.Repeat("s", 12))
		r, _ := newPolicyReconciler(policy)
		reader := &policyReads{Reader: r.Reader}
		r.Reader = reader
		got := reconcile(t, r, ns, name)
		// ResolveName and stampRegistry are the two existing registry reads.
		if reader.registry != 2 || reader.secrets != 1 || !fake.AuthEnabled() || inSyncReason(got) != shellyv1alpha1.ReasonInSync {
			t.Errorf("%q: %d registry, %d Secret reads, reason %q", policy, reader.registry, reader.secrets, inSyncReason(got))
		}
	}
}

func TestRemovalBeforeWifiSecret(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("f", 12)
	createDevice(t, ns, name, "unused", true, false, "plugs")
	cm := createRegistryCM(t, ns, map[string]string{name: `{}`})
	createPasswordSecret(t, ns, strings.Repeat("s", 12))
	cfg := enrollingConfig()
	cfg.Wifi = &shellyv1alpha1.WifiSection{
		Sta: &shellyv1alpha1.WifiNetwork{
			Enable:        new(true),
			SSID:          strings.Repeat("t", 6),
			PassSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "wifi-creds", Key: "new"},
		},
	}
	createEnforceProfile(t, ns, cfg)
	r, sent := newPolicyReconciler(fleet.PolicyRegistered)
	reader := &policyReads{Reader: r.Reader, after: func() {
		setRegistry(t, cm, map[string]string{"other": `{}`})
	}}
	r.Reader = reader
	for range 2 {
		got := reconcile(t, r, ns, name)
		if reader.secrets != 1 || sent.n.Load() != 0 || inSyncReason(got) != shellyv1alpha1.ReasonNotRegistered {
			t.Fatalf("%d Secret reads, %d requests, reason %q", reader.secrets, sent.n.Load(), inSyncReason(got))
		}
	}
}

func TestEarlyOwnKeyDoesNotRotateEnabledPassword(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("a", 12)
	shared := strings.Repeat("s", 12)
	fake := &shellytest.Device{ID: name, MAC: name, Gen: 2, Password: shared}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
	createRegistryCM(t, ns, map[string]string{name: `{}`})
	createEnforceProfile(t, ns, enrollingConfig())
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "device-admin", Labels: map[string]string{fleet.LabelCredential: "true"}},
		StringData: map[string]string{"password": shared, name: strings.Repeat("o", 12)},
	}
	if err := k8sClient.Create(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	r, _ := newPolicyReconciler(fleet.PolicyRegistered)
	if got := inSyncReason(reconcile(t, r, ns, name)); got != shellyv1alpha1.ReasonAuthRequired {
		t.Fatalf("early key: %q", got)
	}
	delete(secret.Data, name)
	if err := k8sClient.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	if got := inSyncReason(reconcile(t, r, ns, name)); got != shellyv1alpha1.ReasonInSync {
		t.Fatalf("restored key: %q", got)
	}
	for _, call := range fake.RecordedCalls() {
		if call.Method == "Shelly.SetAuth" {
			t.Fatal("unexpected password change")
		}
	}
}
