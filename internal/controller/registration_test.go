package controller

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestRegistrationRestoresOnlySelector(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("b", 12)
	srv := shellytest.New(&shellytest.Device{ID: name, MAC: name, Gen: 2})
	defer srv.Close()
	createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
	cm := createRegistryCM(t, ns, nil)
	p := &shellyv1alpha1.ShellyProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "only"},
		Spec: shellyv1alpha1.ShellyProfileSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{shellyv1alpha1.LabelRoom: "test"}},
			Mode:     shellyv1alpha1.ModeObserve,
		},
	}
	if err := k8sClient.Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	r, sent := newPolicyReconciler(fleet.PolicyRegistered)
	for range 2 {
		before := sent.n.Load()
		got := reconcile(t, r, ns, name)
		if inSyncReason(got) != shellyv1alpha1.ReasonNotRegistered || sent.n.Load() != before {
			t.Fatal("expected removal without a request")
		}
		setRegistry(t, cm, map[string]string{name: `{"room":"test"}`})
		got = reconcile(t, r, ns, name)
		if got.Labels[shellyv1alpha1.LabelRoom] != "test" || sent.n.Load() != before {
			t.Fatal("expected labels before selecting the new profile")
		}
		got = reconcile(t, r, ns, name)
		if got.Status.MatchedProfile != p.Name || sent.n.Load() == before {
			t.Fatal("did not resume the only profile")
		}
		got.Spec.Paused = true
		if err := k8sClient.Update(t.Context(), got); err != nil {
			t.Fatal(err)
		}
		setRegistry(t, cm, map[string]string{name: " "})
		before = sent.n.Load()
		got = reconcile(t, r, ns, name)
		if inSyncReason(got) != shellyv1alpha1.ReasonNotRegistered || got.Labels[shellyv1alpha1.LabelRoom] != "" ||
			got.Spec.Approval == nil || len(r.clients) != 0 || sent.n.Load() != before {
			t.Fatal("paused device retained registration")
		}
		got.Spec.Paused = false
		if err := k8sClient.Update(t.Context(), got); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRegistryChangeAfterConfigStopsWrites(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("c", 12)
	fake := &shellytest.Device{ID: name, MAC: name, Gen: 2}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
	cm := createRegistryCM(t, ns, map[string]string{name: `{}`})
	createEnforceProfile(t, ns, enrollingConfig())
	createPasswordSecret(t, ns, strings.Repeat("s", 12))
	r, sent := newPolicyReconciler(fleet.PolicyRegistered)
	sent.after = func(n int32) {
		if n == 2 {
			setRegistry(t, cm, map[string]string{name: `{"room":"test"}`})
		}
	}
	reconcile(t, r, ns, name)
	if sent.n.Load() != 2 || fake.AuthEnabled() || len(r.clients) != 0 {
		t.Fatal("run continued after a change of registry entry")
	}
}
