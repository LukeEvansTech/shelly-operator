package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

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

type failingRegistry struct {
	client.Reader
	failed bool
}

func (r *failingRegistry) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.ConfigMap); ok && r.failed {
		return errors.New("registry unavailable")
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// An update stopped by the registry check never reached the device, so the
// attempt must not hold the device back as one that may be installing.
func TestRegistryStopsFirmwareUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove bool // otherwise the registry read fails
		reason string
	}{
		{"entry removed", true, shellyv1alpha1.ReasonNotRegistered},
		{"registry read fails", false, shellyv1alpha1.ReasonConfigFetchFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns, name := newNamespace(t), strings.Repeat("e", 12)
			fake := pendingUpdateDevice(name, name)
			srv := shellytest.New(fake)
			defer srv.Close()
			createDevice(t, ns, name, hostOf(srv.URL), true, false, "")
			cm := createRegistryCM(t, ns, map[string]string{name: `{}`})
			createUpdateProfile(t, ns, shellyv1alpha1.ModeEnforce, windowAround(-1*time.Hour, 1*time.Hour))
			r, sent := newPolicyReconciler(fleet.PolicyRegistered)
			reader := &failingRegistry{Reader: r.Reader}
			r.Reader = reader
			sent.after = func(n int32) {
				if n != 4 { // the status read that reports the update
					return
				}
				if tc.remove {
					setRegistry(t, cm, map[string]string{"other": `{}`})
				} else {
					reader.failed = true
				}
			}
			got := reconcile(t, r, ns, name)
			if sent.n.Load() != 4 || updateCalls(fake) != 0 || inSyncReason(got) != tc.reason {
				t.Fatalf("%d requests, %d update calls, reason %q", sent.n.Load(), updateCalls(fake), inSyncReason(got))
			}
			if a := got.Status.LastFirmwareUpdate; a == nil || !a.Refused {
				t.Errorf("lastFirmwareUpdate = %+v, want an attempt recorded as refused", a)
			}
		})
	}
}
