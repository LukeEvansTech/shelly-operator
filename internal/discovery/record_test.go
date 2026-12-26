package discovery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

// Addresses from the documentation range, in sort order.
const (
	addrA = "192.0.2.10"
	addrB = "192.0.2.20"
	addrC = "192.0.2.30"
)

// answer is what a host at the given address reported.
func answer(host, mac string) Found {
	return Found{Host: host, Info: &shelly.DeviceInfo{
		ID: "dev-" + mac, MAC: mac, Model: "SNPL-00112UK", App: "PlusPlugUK", Gen: 2,
	}}
}

// newTestSweeper returns an initialized sweeper on a fresh namespace.
func newTestSweeper(t *testing.T) *Sweeper {
	t.Helper()
	s := &Sweeper{Client: k8sClient, Namespace: newNamespace(t)}
	if err := s.init(); err != nil {
		t.Fatal(err)
	}
	return s
}

// mustRecord records answers that must not give an error.
func mustRecord(t *testing.T, s *Sweeper, now time.Time, found ...Found) {
	t.Helper()
	if err := s.record(context.Background(), now, found); err != nil {
		t.Fatal(err)
	}
}

// statusOf returns the status of a device that must exist.
func statusOf(t *testing.T, s *Sweeper, name string) shellyv1alpha1.ShellyDeviceStatus {
	t.Helper()
	var dev shellyv1alpha1.ShellyDevice
	if err := s.Client.Get(context.Background(), types.NamespacedName{Namespace: s.Namespace, Name: name}, &dev); err != nil {
		t.Fatal(err)
	}
	return dev.Status
}

// deviceNames returns the names of all devices, sorted.
func deviceNames(t *testing.T, s *Sweeper) []string {
	t.Helper()
	var list shellyv1alpha1.ShellyDeviceList
	if err := s.Client.List(context.Background(), &list, client.InNamespace(s.Namespace)); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].Name)
	}
	slices.Sort(names)
	return names
}

// inBothOrders runs a test with the answers in the given and in the reverse
// completion order.
func inBothOrders(t *testing.T, found []Found, run func(t *testing.T, found []Found)) {
	t.Helper()
	reversed := slices.Clone(found)
	slices.Reverse(reversed)
	t.Run("in order", func(t *testing.T) { run(t, slices.Clone(found)) })
	t.Run("reversed", func(t *testing.T) { run(t, reversed) })
}

// The recorded address wins while it still reports the MAC, wherever the other
// host sorts and whichever answer came in first.
func TestRecordKeepsRecordedAddress(t *testing.T) {
	for _, recorded := range []string{addrA, addrB} {
		t.Run(recorded, func(t *testing.T) {
			found := []Found{answer(addrA, "AABBCCDDEE20"), answer(addrB, "AA:BB:CC:DD:EE:20")}
			for i := range found {
				if found[i].Host != recorded {
					found[i].Info.Model = "OTHER"
				}
			}
			inBothOrders(t, found, func(t *testing.T, found []Found) {
				s := newTestSweeper(t)
				now := time.Now()
				mustRecord(t, s, now, answer(recorded, "AABBCCDDEE20"))

				later := now.Add(time.Minute)
				err := s.record(context.Background(), later, found)
				if err == nil || !strings.Contains(err.Error(), addrA) || !strings.Contains(err.Error(), addrB) {
					t.Errorf("err = %v, want one that names both hosts", err)
				}
				st := statusOf(t, s, "aabbccddee20")
				if st.Address != recorded || st.Model != "SNPL-00112UK" {
					t.Errorf("address %q, model %q: want the recorded host %s", st.Address, st.Model, recorded)
				}
				if !st.Online || st.LastSeen == nil || st.LastSeen.Unix() != later.Unix() {
					t.Errorf("the recorded device must stay refreshed: %+v", st)
				}
			})
		})
	}
}

// A device whose old address is silent is moved to the one it answers at now.
func TestRecordMovesDevice(t *testing.T) {
	s := newTestSweeper(t)
	now := time.Now()
	mustRecord(t, s, now, answer(addrA, "AABBCCDDEE21"))
	mustRecord(t, s, now.Add(time.Minute), answer(addrB, "AABBCCDDEE21"))

	if st := statusOf(t, s, "aabbccddee21"); st.Address != addrB || !st.Online {
		t.Errorf("device did not move: %+v", st)
	}
}

// Without an answer from the recorded address, two hosts that report one MAC
// change nothing.
func TestRecordHoldsWhenRecordedAddressIsSilent(t *testing.T) {
	found := []Found{answer(addrB, "AABBCCDDEE22"), answer(addrC, "AABBCCDDEE22")}
	inBothOrders(t, found, func(t *testing.T, found []Found) {
		s := newTestSweeper(t)
		now := time.Now()
		mustRecord(t, s, now, answer(addrA, "AABBCCDDEE22"))

		if err := s.record(context.Background(), now.Add(time.Minute), found); err == nil {
			t.Error("want an error")
		}
		st := statusOf(t, s, "aabbccddee22")
		if st.Address != addrA {
			t.Errorf("address = %q, want the recorded %s", st.Address, addrA)
		}
		if st.LastSeen == nil || st.LastSeen.Unix() != now.Unix() {
			t.Errorf("lastSeen = %v, want it unchanged", st.LastSeen)
		}
	})
}

// A new MAC that two hosts report is recorded once a single host reports it.
func TestRecordNewDeviceNeedsOneHost(t *testing.T) {
	found := []Found{answer(addrA, "AABBCCDDEE23"), answer(addrB, "AABBCCDDEE23"), answer(addrC, "AABBCCDDEE24")}
	inBothOrders(t, found, func(t *testing.T, found []Found) {
		s := newTestSweeper(t)
		if err := s.record(context.Background(), time.Now(), found); err == nil {
			t.Error("want an error")
		}
		if got := deviceNames(t, s); !slices.Equal(got, []string{"aabbccddee24"}) {
			t.Errorf("devices = %v, want only the one without a clash", got)
		}
		mustRecord(t, s, time.Now(), answer(addrB, "AABBCCDDEE23"))
		if st := statusOf(t, s, "aabbccddee23"); st.Address != addrB {
			t.Errorf("address = %q, want %s", st.Address, addrB)
		}
	})
}

func TestRecordLimitsNewDevicesPerSweep(t *testing.T) {
	found := []Found{
		answer("192.0.2.1", "AABBCCDDEE33"),
		answer("192.0.2.2", "AABBCCDDEE32"),
		answer("192.0.2.3", "AABBCCDDEE31"),
		answer("192.0.2.9", "AABBCCDDEE30"), // known, at a new address
	}
	inBothOrders(t, found, func(t *testing.T, found []Found) {
		s := newTestSweeper(t)
		mustRecord(t, s, time.Now(), answer("192.0.2.8", "AABBCCDDEE30"))

		s.newPerSweep = 2
		err := s.record(context.Background(), time.Now(), slices.Clone(found))
		if err == nil || strings.Count(err.Error(), "limit of 2 new devices") != 1 {
			t.Errorf("err = %v, want the limit once", err)
		}
		if got, want := deviceNames(t, s), []string{"aabbccddee30", "aabbccddee32", "aabbccddee33"}; !slices.Equal(got, want) {
			t.Errorf("devices = %v, want %v", got, want)
		}
		if st := statusOf(t, s, "aabbccddee30"); st.Address != "192.0.2.9" {
			t.Errorf("known device not updated: address = %q", st.Address)
		}

		// The next sweep records what was left over.
		mustRecord(t, s, time.Now(), found...)
		if got := deviceNames(t, s); len(got) != 4 {
			t.Errorf("devices = %v, want 4", got)
		}
	})
}

func TestRecordLimitsDevicesInTotal(t *testing.T) {
	s := newTestSweeper(t)
	mustRecord(t, s, time.Now(), answer("192.0.2.8", "AABBCCDDEE40"))

	s.total = 2
	found := []Found{
		answer("192.0.2.1", "AABBCCDDEE41"),
		answer("192.0.2.2", "AABBCCDDEE42"),
		answer("192.0.2.3", "AABBCCDDEE43"),
		answer("192.0.2.9", "AABBCCDDEE40"), // known, at a new address
	}
	// The second sweep starts at the limit and must not add to it.
	for range 2 {
		err := s.record(context.Background(), time.Now(), slices.Clone(found))
		if err == nil || strings.Count(err.Error(), "limit of 2 devices") != 1 {
			t.Errorf("err = %v, want the limit once", err)
		}
		if got, want := deviceNames(t, s), []string{"aabbccddee40", "aabbccddee41"}; !slices.Equal(got, want) {
			t.Errorf("devices = %v, want %v", got, want)
		}
		if st := statusOf(t, s, "aabbccddee40"); st.Address != "192.0.2.9" {
			t.Errorf("known device not updated: address = %q", st.Address)
		}
	}
}

// A device whose address now answers as another device is offline.
func TestRecordMarksDisplacedDeviceOffline(t *testing.T) {
	s := newTestSweeper(t)
	now := time.Now()
	mustRecord(t, s, now, answer(addrA, "AABBCCDDEE50"), answer(addrB, "AABBCCDDEE51"))
	mustRecord(t, s, now.Add(time.Minute), answer(addrA, "AABBCCDDEE52"))

	st := statusOf(t, s, "aabbccddee50")
	if st.Online {
		t.Error("the device that lost its address should be offline")
	}
	if st.LastSeen == nil || st.LastSeen.Unix() != now.Unix() {
		t.Errorf("lastSeen = %v, want it preserved", st.LastSeen)
	}
	if st := statusOf(t, s, "aabbccddee51"); !st.Online {
		t.Error("a silent device that keeps its address stays online until it is stale")
	}
	if st := statusOf(t, s, "aabbccddee52"); !st.Online || st.Address != addrA {
		t.Errorf("the new device should be online at %s: %+v", addrA, st)
	}
}

// Two devices that swapped addresses both stay online.
func TestRecordSwappedAddresses(t *testing.T) {
	found := []Found{answer(addrA, "AABBCCDDEE54"), answer(addrB, "AABBCCDDEE53")}
	inBothOrders(t, found, func(t *testing.T, found []Found) {
		s := newTestSweeper(t)
		now := time.Now()
		mustRecord(t, s, now, answer(addrA, "AABBCCDDEE53"), answer(addrB, "AABBCCDDEE54"))
		mustRecord(t, s, now.Add(time.Minute), found...)

		for name, want := range map[string]string{"aabbccddee53": addrB, "aabbccddee54": addrA} {
			if st := statusOf(t, s, name); st.Address != want || !st.Online {
				t.Errorf("%s: want online at %s, got %+v", name, want, st)
			}
		}
	})
}

// The same rules through a real sweep: the recorded host wins while it
// answers, and the device moves once it is silent.
func TestRunOnceTwoHostsOneMAC(t *testing.T) {
	ctx := context.Background()
	ns := newNamespace(t)
	first := shellytest.New(&shellytest.Device{ID: "dev", MAC: "AABBCCDDEE60", Model: "SNPL-00112UK", App: "PlusPlugUK", Gen: 2})
	defer first.Close()
	second := shellytest.New(&shellytest.Device{ID: "dev", MAC: "AABBCCDDEE60", Model: "SNPL-00112UK", App: "PlusPlugUK", Gen: 2})
	defer second.Close()

	alone := &Sweeper{Client: k8sClient, Namespace: ns, ExtraHosts: []string{hostOf(first.URL)}}
	if err := alone.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	both := &Sweeper{Client: k8sClient, Namespace: ns, ExtraHosts: []string{hostOf(second.URL), hostOf(first.URL)}}
	if err := both.RunOnce(ctx); err == nil {
		t.Error("want an error while two hosts report one MAC")
	}
	if st := statusOf(t, both, "aabbccddee60"); st.Address != hostOf(first.URL) {
		t.Errorf("address = %q, want the recorded %q", st.Address, hostOf(first.URL))
	}

	first.Close()
	if err := both.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, both, "aabbccddee60"); st.Address != hostOf(second.URL) || !st.Online {
		t.Errorf("device did not move to %q: %+v", hostOf(second.URL), st)
	}
}

// Overlapping CIDRs must not make one host look like two.
func TestInitProbesEachAddressOnce(t *testing.T) {
	s := &Sweeper{CIDRs: []string{"192.0.2.0/29", "192.0.2.0/30"}, ExtraHosts: []string{"192.0.2.6"}}
	if err := s.init(); err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, 6)
	for i := 1; i <= 6; i++ {
		want = append(want, fmt.Sprintf("192.0.2.%d", i))
	}
	if !slices.Equal(s.targets, want) {
		t.Errorf("targets = %v, want %v", s.targets, want)
	}
}
