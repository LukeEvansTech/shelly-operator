package dashboard

import (
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestLiveReadFollowsDevicePolicy(t *testing.T) {
	const mac, name = "AABBCCDDEE68", "aabbccddee68"
	for _, tc := range []struct {
		name   string
		policy fleet.DevicePolicy
		key    string // the registry has one entry, under this key
		live   bool
	}{
		{"approved", fleet.PolicyApproved, "other", true},
		{"registered", fleet.PolicyRegistered, name, true},
		{"not registered", fleet.PolicyRegistered, "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := newNamespace(t)
			fake := &shellytest.Device{ID: "dev68", MAC: mac, Gen: 2}
			srv := shellytest.New(fake)
			defer srv.Close()
			createDashDevice(t, ns, mac, hostOf(srv.URL), true, "plugs", nil)
			createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{
				Auth: &shellyv1alpha1.AuthSection{
					PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "fixture", Key: "value"},
				},
			})
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shelly-registry"},
				Data:       map[string]string{tc.key: `{}`},
			}
			if err := k8sClient.Create(t.Context(), cm); err != nil {
				t.Fatal(err)
			}

			s := newServer(ns)
			reader := &liveReader{Reader: s.Reader}
			s.Reader, s.RegistryName, s.DevicePolicy = reader, cm.Name, tc.policy
			if code, _ := get(t, s, "/device/"+name); code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			if got := len(fake.RecordedCalls()) > 0; got != tc.live {
				t.Errorf("live read = %t, want %t", got, tc.live)
			}
			if got := reader.secrets.Load() > 0; got != tc.live {
				t.Errorf("Secret read = %t, want %t", got, tc.live)
			}
		})
	}
}
