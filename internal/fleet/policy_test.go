package fleet

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

func TestParseDevicePolicy(t *testing.T) {
	for name, needsRegistry := range map[string]bool{
		"approved": false, "registered": true, "own-password": true,
	} {
		p, err := ParseDevicePolicy(name)
		if err != nil || string(p) != name || p.NeedsRegistry() != needsRegistry {
			t.Errorf("%s: got %q, needs registry %t, err %v", name, p, p.NeedsRegistry(), err)
		}
	}
	for _, name := range []string{"", "Registered", "none"} {
		if _, err := ParseDevicePolicy(name); err == nil {
			t.Errorf("%q must not be accepted", name)
		}
	}
	if DevicePolicy("").NeedsRegistry() {
		t.Error("the zero value must need the approval alone")
	}
}

func TestCheckRegistered(t *testing.T) {
	registry := func(entry string) stubReader {
		return stubReader{cms: map[string]*corev1.ConfigMap{
			"shelly-registry": {Data: map[string]string{"aabbccddee01": entry, "other": `{"room":"den"}`}},
		}}
	}
	readErr := errors.New("api unavailable")
	for _, tc := range []struct {
		name     string
		reader   stubReader
		registry string
		want     error // nil = registered
		anyError bool
	}{
		{name: "entry", reader: registry(`{"room":"lounge"}`), registry: "shelly-registry"},
		{name: "entry without fields", reader: registry(`{}`), registry: "shelly-registry"},
		{name: "empty value", reader: registry(" "), registry: "shelly-registry", want: ErrNotRegistered},
		{name: "null", reader: registry("null"), registry: "shelly-registry", want: ErrNotRegistered},
		{name: "no ConfigMap", registry: "shelly-registry", want: ErrNotRegistered},
		{name: "registry disabled", reader: registry(`{}`), want: ErrNotRegistered},
		{name: "failed read", reader: stubReader{err: readErr}, registry: "shelly-registry", want: readErr},
		{name: "not an object", reader: registry(`"lounge"`), registry: "shelly-registry", anyError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, policy := range []DevicePolicy{PolicyRegistered, PolicyOwnPassword} {
				err := CheckRegistered(t.Context(), tc.reader, dev(""), tc.registry, policy)
				if tc.anyError {
					if err == nil || errors.Is(err, ErrNotRegistered) {
						t.Errorf("%s: want a parse error, got %v", policy, err)
					}
				} else if !errors.Is(err, tc.want) {
					t.Errorf("%s: got %v, want %v", policy, err, tc.want)
				}
			}
			if err := CheckRegistered(t.Context(), tc.reader, dev(""), tc.registry, PolicyApproved); err != nil {
				t.Errorf("approved must not look at the registry, got %v", err)
			}
		})
	}
}

func TestResolveDevicePassword(t *testing.T) {
	const own, shared = "aabbccddee01", "password"
	ownValue, sharedValue := strings.Repeat("o", 12), strings.Repeat("s", 12)
	auth := &shellyv1alpha1.AuthSection{PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "creds", Key: shared}}
	for _, tc := range []struct {
		name   string
		policy DevicePolicy
		data   map[string]string
		want   string // "" = an error
	}{
		{"approved ignores the own value", PolicyApproved, map[string]string{own: ownValue, shared: sharedValue}, sharedValue},
		{"registered prefers the own value", PolicyRegistered, map[string]string{own: ownValue, shared: sharedValue}, ownValue},
		{"registered falls back", PolicyRegistered, map[string]string{shared: sharedValue}, sharedValue},
		{"registered with an empty own value", PolicyRegistered, map[string]string{own: "", shared: sharedValue}, ""},
		{"registered without any value", PolicyRegistered, map[string]string{"other": ownValue}, ""},
		{"own-password uses the own value", PolicyOwnPassword, map[string]string{own: ownValue, shared: sharedValue}, ownValue},
		{"own-password does not fall back", PolicyOwnPassword, map[string]string{shared: sharedValue}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := &corev1.Secret{Data: map[string][]byte{}}
			for k, v := range tc.data {
				secret.Data[k] = []byte(v)
			}
			r := stubReader{secrets: map[string]*corev1.Secret{"creds": secret}}
			if got, err := ResolveDevicePassword(t.Context(), r, dev(""), auth, tc.policy); err == nil || got != "" {
				t.Error("a Secret without the credential label must not resolve")
			}
			secret.ObjectMeta = metav1.ObjectMeta{Labels: map[string]string{LabelCredential: "true"}}
			got, err := ResolveDevicePassword(t.Context(), r, dev(""), auth, tc.policy)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("got length %d, err %v", len(got), err)
			}
			if err != nil && (strings.Contains(err.Error(), ownValue) || strings.Contains(err.Error(), sharedValue)) {
				t.Error("the error must not hold a value")
			}
		})
	}
	for _, p := range []DevicePolicy{PolicyApproved, PolicyRegistered, PolicyOwnPassword} {
		for _, section := range []*shellyv1alpha1.AuthSection{nil, {}} {
			got, err := ResolveDevicePassword(t.Context(), stubReader{}, dev(""), section, p)
			if got != "" || (err != nil) != (p == PolicyOwnPassword) {
				t.Errorf("%s without reference: got length %d, err %v", p, len(got), err)
			}
		}
	}
	if _, err := ResolveDevicePassword(t.Context(), stubReader{}, dev(""), auth, PolicyOwnPassword); err == nil {
		t.Error("missing Secret must stop the read")
	}
}
