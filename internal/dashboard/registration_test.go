package dashboard

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

type afterProbe func()

func (f afterProbe) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		f()
	}
	return resp, err
}

func TestLiveReadRechecksBeforeSecret(t *testing.T) {
	for _, change := range []string{"registration", "approval"} {
		t.Run(change, func(t *testing.T) {
			ns, name := newNamespace(t), strings.Repeat("d", 12)
			fake := &shellytest.Device{ID: name, MAC: name, Gen: 2}
			srv := shellytest.New(fake)
			defer srv.Close()
			createDashDevice(t, ns, name, hostOf(srv.URL), true, "plugs", nil)
			createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{
				Auth: &shellyv1alpha1.AuthSection{
					PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "fixture", Key: "value"},
				},
			})
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shelly-registry"},
				Data:       map[string]string{name: `{}`},
			}
			if err := k8sClient.Create(t.Context(), cm); err != nil {
				t.Fatal(err)
			}
			s := newServer(ns)
			reader := &liveReader{Reader: s.Reader}
			s.Reader, s.RegistryName, s.DevicePolicy = reader, cm.Name, fleet.PolicyRegistered
			requests := 0
			s.HTTP = &http.Client{Transport: afterProbe(func() {
				requests++
				if change == "registration" {
					if err := k8sClient.Delete(t.Context(), cm); err != nil {
						t.Fatal(err)
					}
					return
				}
				var dev shellyv1alpha1.ShellyDevice
				if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, &dev); err != nil {
					t.Fatal(err)
				}
				dev.Spec.Approval = nil
				if err := k8sClient.Update(t.Context(), &dev); err != nil {
					t.Fatal(err)
				}
			})}
			if code, _ := get(t, s, "/device/"+name); code != http.StatusOK || requests != 1 || reader.secrets.Load() != 0 {
				t.Fatalf("status %d, requests %d, Secrets %d", code, requests, reader.secrets.Load())
			}
		})
	}
}

// The entry goes after the client's identity probe, once the Secret is read.
func TestLiveReadRechecksBeforeConfig(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("e", 12)
	fake := &shellytest.Device{ID: name, MAC: name, Gen: 2}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDashDevice(t, ns, name, hostOf(srv.URL), true, "plugs", nil)
	createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "fixture", Key: "value"},
		},
	})
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shelly-registry"},
		Data:       map[string]string{name: `{}`},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "fixture", Labels: map[string]string{fleet.LabelCredential: "true"}},
		StringData: map[string]string{"value": "fixture"},
	}
	for _, obj := range []client.Object{cm, secret} {
		if err := k8sClient.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	s := newServer(ns)
	reader := &liveReader{Reader: s.Reader}
	s.Reader, s.RegistryName, s.DevicePolicy = reader, cm.Name, fleet.PolicyRegistered
	requests := 0
	s.HTTP = &http.Client{Transport: afterProbe(func() {
		requests++
		if requests == 2 {
			if err := k8sClient.Delete(t.Context(), cm); err != nil {
				t.Fatal(err)
			}
		}
	})}
	code, _ := get(t, s, "/device/"+name)
	if code != http.StatusOK || requests != 2 || reader.secrets.Load() != 1 || len(fake.RecordedCalls()) != 0 {
		t.Fatalf("status %d, requests %d, Secrets %d, calls %d", code, requests, reader.secrets.Load(), len(fake.RecordedCalls()))
	}
}
