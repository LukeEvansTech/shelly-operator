package controller

import (
	"strings"
	"testing"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

func TestOwnPasswordRequiresReference(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("a", 12)
	createDevice(t, ns, name, "unused", true, false, "")
	createRegistryCM(t, ns, map[string]string{name: `{}`})
	createEnforceProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	r, sent := newPolicyReconciler(fleet.PolicyOwnPassword)
	got := reconcile(t, r, ns, name)
	if reason := inSyncReason(got); reason != shellyv1alpha1.ReasonCredentialsError || sent.n.Load() != 0 {
		t.Fatalf("reason %q after %d requests", reason, sent.n.Load())
	}
}
