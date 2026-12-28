package controller

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

// newPolicyReconciler also returns the transport that counts its requests.
func newPolicyReconciler(policy fleet.DevicePolicy) (*ShellyDeviceReconciler, *countingTransport) {
	sent := &countingTransport{}
	r := newRegistryReconciler()
	r.DevicePolicy = policy
	r.HTTP = &http.Client{Transport: sent}
	return r, sent
}

func setRegistry(t *testing.T, cm *corev1.ConfigMap, data map[string]string) {
	t.Helper()
	cm.Data = data
	if err := k8sClient.Update(t.Context(), cm); err != nil {
		t.Fatal(err)
	}
}

func enrollingConfig() shellyv1alpha1.ProfileConfig {
	return shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			Enable:            new(true),
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "device-admin", Key: "password"},
		},
	}
}

func TestDevicePolicyGate(t *testing.T) {
	const mac, name = "AABBCCDDEEB0", "aabbccddeeb0"
	entry := map[string]string{name: `{"room":"lounge"}`}
	for _, tc := range []struct {
		name     string
		policy   fleet.DevicePolicy
		registry map[string]string
		reason   string
	}{
		{"default without an entry", "", nil, shellyv1alpha1.ReasonInSync},
		{"approved without an entry", fleet.PolicyApproved, nil, shellyv1alpha1.ReasonInSync},
		{"registered with an entry", fleet.PolicyRegistered, entry, shellyv1alpha1.ReasonInSync},
		{"registered without an entry", fleet.PolicyRegistered, nil, shellyv1alpha1.ReasonNotRegistered},
		{"registered with another entry", fleet.PolicyRegistered,
			map[string]string{"other": `{"room":"lounge"}`}, shellyv1alpha1.ReasonNotRegistered},
		{"registered with an invalid entry", fleet.PolicyRegistered,
			map[string]string{name: "lounge"}, shellyv1alpha1.ReasonConfigFetchFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := newNamespace(t)
			fake := &shellytest.Device{ID: "policy", MAC: mac, Gen: 2}
			srv := shellytest.New(fake)
			defer srv.Close()
			createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
			createRegistryCM(t, ns, tc.registry)
			createPasswordSecret(t, ns, strings.Repeat("s", 12))
			createEnforceProfile(t, ns, enrollingConfig())

			r, sent := newPolicyReconciler(tc.policy)
			got := reconcile(t, r, ns, name)
			if reason := inSyncReason(got); reason != tc.reason {
				t.Errorf("InSync reason = %q, want %q", reason, tc.reason)
			}
			managed := tc.reason == shellyv1alpha1.ReasonInSync
			if fake.AuthEnabled() != managed || (sent.n.Load() > 0) != managed {
				t.Errorf("auth enabled = %t after %d requests, want managed = %t",
					fake.AuthEnabled(), sent.n.Load(), managed)
			}
		})
	}
}

// The registry comes before the Secrets: a device without an entry whose
// profile names a missing Secret reports the registry, not the Secret.
func TestNotRegisteredReadsNoSecret(t *testing.T) {
	ns := newNamespace(t)
	createDevice(t, ns, "AABBCCDDEEB1", "127.0.0.1:1", true, false, "")
	createEnforceProfile(t, ns, enrollingConfig()) // its Secret does not exist
	r, _ := newPolicyReconciler(fleet.PolicyRegistered)
	if got := inSyncReason(reconcile(t, r, ns, "aabbccddeeb1")); got != shellyv1alpha1.ReasonNotRegistered {
		t.Errorf("InSync reason = %q, want %q", got, shellyv1alpha1.ReasonNotRegistered)
	}
}

func TestDeviceRemovedFromRegistryAndAddedAgain(t *testing.T) {
	ns := newNamespace(t)
	const mac, name = "AABBCCDDEEB2", "aabbccddeeb2"
	srv := shellytest.New(&shellytest.Device{ID: "policy", MAC: mac, Gen: 2})
	defer srv.Close()
	createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
	entry := map[string]string{name: `{"room":"lounge","note":"shelf","labels":{"power-policy":"infra"}}`}
	cm := createRegistryCM(t, ns, entry)
	createProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	policyLabel := shellyv1alpha1.LabelRegistryPrefix + "power-policy"

	r, sent := newPolicyReconciler(fleet.PolicyRegistered)
	got := reconcile(t, r, ns, name)
	if inSyncReason(got) != shellyv1alpha1.ReasonInSync || got.Labels[policyLabel] != "infra" || len(r.clients) != 1 {
		t.Fatalf("precondition: reason %q, labels %v, %d sessions", inSyncReason(got), got.Labels, len(r.clients))
	}

	setRegistry(t, cm, map[string]string{"other": `{}`})
	before := sent.n.Load()
	for range 2 { // the second run finds nothing left to clear
		got = reconcile(t, r, ns, name)
		if inSyncReason(got) != shellyv1alpha1.ReasonNotRegistered || got.Status.MatchedProfile != "" {
			t.Errorf("reason %q, profile %q after removal", inSyncReason(got), got.Status.MatchedProfile)
		}
		for _, key := range []string{shellyv1alpha1.LabelRoom, policyLabel} {
			if v, ok := got.Labels[key]; ok {
				t.Errorf("label %s = %q must go with the entry", key, v)
			}
		}
		if got.Labels[shellyv1alpha1.LabelApp] == "" || got.Spec.Approval == nil {
			t.Error("discovery labels and the approval must stay")
		}
	}
	if sent.n.Load() != before || len(r.clients) != 0 {
		t.Errorf("sent %d requests and kept %d sessions after removal", sent.n.Load()-before, len(r.clients))
	}

	setRegistry(t, cm, entry)
	got = reconcile(t, r, ns, name)
	if inSyncReason(got) != shellyv1alpha1.ReasonInSync || got.Labels[shellyv1alpha1.LabelRoom] != "lounge" {
		t.Errorf("reason %q, labels %v after the entry returned", inSyncReason(got), got.Labels)
	}
}

func TestRegistryEntryRemovedDuringRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after int32 // each RPC is an identity probe and a POST
	}{
		{"before the config read", 1},
		{"before the status read", 2},
		{"before the auth change", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := newNamespace(t)
			const mac, name = "AABBCCDDEEB3", "aabbccddeeb3"
			fake := &shellytest.Device{ID: "policy", MAC: mac, Gen: 2}
			srv := shellytest.New(fake)
			defer srv.Close()
			createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
			cm := createRegistryCM(t, ns, map[string]string{name: `{}`})
			createPasswordSecret(t, ns, strings.Repeat("s", 12))
			createEnforceProfile(t, ns, enrollingConfig())

			r, sent := newPolicyReconciler(fleet.PolicyRegistered)
			sent.after = func(n int32) {
				if n == tc.after {
					setRegistry(t, cm, map[string]string{"other": `{}`})
				}
			}
			got := reconcile(t, r, ns, name)
			if sent.n.Load() != tc.after || fake.AuthEnabled() || len(r.clients) != 0 {
				t.Fatalf("sent %d requests, want to stop after %d", sent.n.Load(), tc.after)
			}
			if inSyncReason(got) != shellyv1alpha1.ReasonNotRegistered || shellyv1alpha1.AuthRequired(&got.Status) {
				t.Errorf("removal before enrollment: reason %q, auth required %t",
					inSyncReason(got), shellyv1alpha1.AuthRequired(&got.Status))
			}
			got = reconcile(t, r, ns, name)
			if sent.n.Load() != tc.after || inSyncReason(got) != shellyv1alpha1.ReasonNotRegistered {
				t.Errorf("next run: %d requests, reason %q", sent.n.Load(), inSyncReason(got))
			}
		})
	}
}

// The profile is matched before the registry labels are stamped. When the
// stamp changes the match, the run must not use the earlier profile.
func TestRegistryLabelChangeEndsRun(t *testing.T) {
	ns := newNamespace(t)
	const mac, name = "AABBCCDDEEB4", "aabbccddeeb4"
	fake := &shellytest.Device{ID: "policy", MAC: mac, Gen: 2}
	srv := shellytest.New(fake)
	defer srv.Close()
	dev := createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
	dev.Labels[shellyv1alpha1.LabelRoom] = "lounge"
	if err := k8sClient.Update(t.Context(), dev); err != nil {
		t.Fatal(err)
	}
	createRegistryCM(t, ns, map[string]string{name: `{"name":"spare"}`}) // the room is gone
	createPasswordSecret(t, ns, strings.Repeat("s", 12))
	createProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	managed := &shellyv1alpha1.ShellyProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "managed"},
		Spec: shellyv1alpha1.ShellyProfileSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{shellyv1alpha1.LabelRoom: "lounge"}},
			Priority: 10,
			Mode:     shellyv1alpha1.ModeEnforce,
			Config:   enrollingConfig(),
		},
	}
	if err := k8sClient.Create(t.Context(), managed); err != nil {
		t.Fatal(err)
	}

	r, sent := newPolicyReconciler(fleet.PolicyRegistered)
	got := reconcile(t, r, ns, name)
	if _, ok := got.Labels[shellyv1alpha1.LabelRoom]; ok || sent.n.Load() != 0 {
		t.Fatalf("labels %v after %d requests, want the stamp alone", got.Labels, sent.n.Load())
	}
	got = reconcile(t, r, ns, name)
	if got.Status.MatchedProfile != "plugs" || inSyncReason(got) != shellyv1alpha1.ReasonInSync || fake.AuthEnabled() {
		t.Errorf("profile %q, reason %q, auth enabled = %t",
			got.Status.MatchedProfile, inSyncReason(got), fake.AuthEnabled())
	}
}

// Enrollment uses the password that the policy selects.
func TestEnrollmentPasswordFollowsPolicy(t *testing.T) {
	const mac, name = "AABBCCDDEEB5", "aabbccddeeb5"
	own, shared := strings.Repeat("o", 12), strings.Repeat("s", 12)
	for _, tc := range []struct {
		name   string
		policy fleet.DevicePolicy
		hasOwn bool
		want   string // "" = CredentialsError and nothing sent
	}{
		{"approved", fleet.PolicyApproved, true, shared},
		{"registered", fleet.PolicyRegistered, true, own},
		{"registered without an own password", fleet.PolicyRegistered, false, shared},
		{"own-password", fleet.PolicyOwnPassword, true, own},
		{"own-password without one", fleet.PolicyOwnPassword, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := newNamespace(t)
			fake := &shellytest.Device{ID: "policy", MAC: mac, Gen: 2}
			srv := shellytest.New(fake)
			defer srv.Close()
			createDevice(t, ns, mac, hostOf(srv.URL), true, false, "")
			createRegistryCM(t, ns, map[string]string{name: `{}`})
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "device-admin", Labels: map[string]string{fleet.LabelCredential: "true"}},
				StringData: map[string]string{"password": shared},
			}
			if tc.hasOwn {
				secret.StringData[name] = own
			}
			if err := k8sClient.Create(t.Context(), secret); err != nil {
				t.Fatal(err)
			}
			createEnforceProfile(t, ns, enrollingConfig())

			r, sent := newPolicyReconciler(tc.policy)
			got := reconcile(t, r, ns, name)
			if tc.want == "" {
				if inSyncReason(got) != shellyv1alpha1.ReasonCredentialsError || sent.n.Load() != 0 {
					t.Errorf("reason %q after %d requests", inSyncReason(got), sent.n.Load())
				}
				return
			}
			if inSyncReason(got) != shellyv1alpha1.ReasonInSync || !fake.AuthEnabled() {
				t.Fatalf("reason %q, auth enabled = %t", inSyncReason(got), fake.AuthEnabled())
			}
			c := shelly.NewDeviceClient(hostOf(srv.URL), name, fake.ID, tc.want, nil)
			if _, err := c.GetConfig(t.Context()); err != nil {
				t.Errorf("the device did not get the expected password: %v", err)
			}
		})
	}
}
