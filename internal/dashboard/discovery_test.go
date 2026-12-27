package dashboard

import (
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestDetailWaitsForDiscoveryLabels(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("a", 12)
	fake := &shellytest.Device{ID: name, MAC: name, Gen: 2}
	srv := shellytest.New(fake)
	defer srv.Close()
	createDashDevice(t, ns, name, hostOf(srv.URL), true, "plugs", nil)
	createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	var dev shellyv1alpha1.ShellyDevice
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, &dev); err != nil {
		t.Fatal(err)
	}
	delete(dev.Labels, shellyv1alpha1.LabelModel)
	if err := k8sClient.Update(t.Context(), &dev); err != nil {
		t.Fatal(err)
	}
	s := newServer(ns)
	s.Reader = nil
	_, body := get(t, s, "/device/"+name)
	if !strings.Contains(body, "Waiting for discovery") || len(fake.RecordedCalls()) != 0 {
		t.Fatal("partial discovery should use stored status")
	}
	_, body = get(t, s, "/profiles")
	if !strings.Contains(body, "0 devices") {
		t.Fatal("partial discovery should not count towards the matching profile")
	}
}
