package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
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
// leave the address and freshness unchanged.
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

type deletingClient struct{ client.Client }

func (c deletingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if key.Name == "previous" {
		return c.Client.Delete(ctx, obj)
	}
	return nil
}

func TestRecordChargesRecreation(t *testing.T) {
	s := newTestSweeper(t)
	mustRecord(t, s, time.Now(), answer(addrB, "previous"))
	s.newPerSweep = 1
	s.Client = deletingClient{s.Client}
	err := s.record(context.Background(), time.Now(), []Found{answer(addrA, "first"), answer(addrB, "previous")})
	if err == nil || !strings.Contains(err.Error(), "per sweep") {
		t.Errorf("expected sweep limit, got %v", err)
	}
	if got := deviceNames(t, s); !slices.Equal(got, []string{"first"}) {
		t.Errorf("unexpected devices: %v", got)
	}
}

type emptyListClient struct{ client.Client }

func (emptyListClient) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return nil
}

func TestRecordUsesCurrentCount(t *testing.T) {
	s := newTestSweeper(t)
	mustRecord(t, s, time.Now(), answer(addrA, "previous"))
	s.total = 1
	s.Client = emptyListClient{s.Client}
	err := s.record(context.Background(), time.Now(), []Found{answer(addrB, "next")})
	if err == nil || !strings.Contains(err.Error(), "limit of 1 devices") {
		t.Errorf("expected total limit, got %v", err)
	}
	s.Client = k8sClient
	if got := deviceNames(t, s); !slices.Equal(got, []string{"previous"}) {
		t.Errorf("unexpected devices: %v", got)
	}
}

type failedStatusClient struct{ client.Client }

func (c failedStatusClient) Status() client.SubResourceWriter {
	return failedStatusWriter{c.Client.Status()}
}

type failedStatusWriter struct{ client.SubResourceWriter }

func (failedStatusWriter) Update(context.Context, client.Object, ...client.SubResourceUpdateOption) error {
	return fmt.Errorf("status unavailable")
}

func TestRecordChargesCreateBeforeStatus(t *testing.T) {
	s := newTestSweeper(t)
	s.newPerSweep = 1
	s.Client = failedStatusClient{s.Client}
	err := s.record(context.Background(), time.Now(), []Found{answer(addrA, "first"), answer(addrB, "second")})
	if err == nil || !strings.Contains(err.Error(), "status unavailable") || !strings.Contains(err.Error(), "per sweep") {
		t.Errorf("expected status error and sweep limit, got %v", err)
	}
	if got := deviceNames(t, s); !slices.Equal(got, []string{"first"}) {
		t.Errorf("unexpected devices: %v", got)
	}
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

// Simulate a recent owner beyond the first page without creating a large fleet.
type historicalClient struct{ client.Client }

func (c historicalClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	var options client.ListOptions
	options.ApplyOptions(opts)
	if options.Limit > 0 {
		list.(*shellyv1alpha1.ShellyDeviceList).Items = make([]shellyv1alpha1.ShellyDevice, options.Limit)
		return nil
	}
	return c.Client.List(ctx, list, opts...)
}

func TestRecordChecksOwnersBeyondSweepLimit(t *testing.T) {
	s := newTestSweeper(t)
	now := time.Now()
	mustRecord(t, s, now, answer(addrA, "previous"), answer(addrB, "moving"))
	s.Client = historicalClient{s.Client}
	s.Reader = s.Client
	mustRecord(t, s, now.Add(time.Minute), answer(addrA, "moving"))
	if st := statusOf(t, s, "previous"); st.Online || st.LastSeen == nil || st.LastSeen.Unix() != now.Unix() {
		t.Errorf("recent owner was missed: %+v", st)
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

// changeStatus updates the status of a device as another writer would.
func changeStatus(ctx context.Context, c client.Client, key client.ObjectKey, change func(*shellyv1alpha1.ShellyDeviceStatus)) error {
	var dev shellyv1alpha1.ShellyDevice
	if err := c.Get(ctx, key, &dev); err != nil {
		return err
	}
	change(&dev.Status)
	return c.Status().Update(ctx, &dev)
}

// racingClient lets another writer change each device right after it was read,
// so that a write based on that read conflicts. It counts the reads.
type racingClient struct {
	client.Client
	change func(*shellyv1alpha1.ShellyDeviceStatus)
	gets   int
}

func (c *racingClient) Get(
	ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
) error {
	c.gets++
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if c.change == nil || c.gets > 1 {
		return nil
	}
	return changeStatus(ctx, c.Client, key, c.change)
}

// A displaced device may change after the sweep listed it. A change that
// settles its address or state is kept; any other does not keep it online.
func TestMarkDisplacedAfterConcurrentChange(t *testing.T) {
	setFirmware := func(st *shellyv1alpha1.ShellyDeviceStatus) { st.AvailableFirmware = "2.0.1" }
	cases := []struct {
		name string
		// afterList changes the device between the list and the read,
		// afterRead between the read and the write.
		afterList, afterRead func(*shellyv1alpha1.ShellyDeviceStatus)
		wantAddress          string
		wantOnline           bool
	}{
		{name: "unchanged", wantAddress: addrA},
		{name: "unrelated change", afterList: setFirmware, wantAddress: addrA},
		{
			name:        "moved",
			afterList:   func(st *shellyv1alpha1.ShellyDeviceStatus) { st.Address = addrC },
			wantAddress: addrC,
			wantOnline:  true,
		},
		{
			name:        "already offline",
			afterList:   func(st *shellyv1alpha1.ShellyDeviceStatus) { st.Online = false },
			wantAddress: addrA,
		},
		{name: "conflict on the write", afterRead: setFirmware, wantAddress: addrA},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestSweeper(t)
			// The second device keeps its address, so it must not be read.
			mustRecord(t, s, time.Now(), answer(addrA, "AABBCCDDEE55"), answer(addrB, "AABBCCDDEE56"))
			var known shellyv1alpha1.ShellyDeviceList
			if err := s.Client.List(ctx, &known, client.InNamespace(s.Namespace)); err != nil {
				t.Fatal(err)
			}
			key := client.ObjectKey{Namespace: s.Namespace, Name: "aabbccddee55"}
			if c.afterList != nil {
				if err := changeStatus(ctx, s.Client, key, c.afterList); err != nil {
					t.Fatal(err)
				}
			}
			var before shellyv1alpha1.ShellyDevice
			if err := s.Client.Get(ctx, key, &before); err != nil {
				t.Fatal(err)
			}

			racing := &racingClient{Client: s.Client, change: c.afterRead}
			if err := markDisplaced(ctx, racing, known.Items, map[string]string{"aabbccddee57": addrA}); err != nil {
				t.Fatal(err)
			}
			wantReads := 1
			if c.afterRead != nil {
				wantReads++
			}
			if racing.gets != wantReads {
				t.Errorf("reads = %d, want %d", racing.gets, wantReads)
			}
			var after shellyv1alpha1.ShellyDevice
			if err := s.Client.Get(ctx, key, &after); err != nil {
				t.Fatal(err)
			}
			if after.Status.Address != c.wantAddress || after.Status.Online != c.wantOnline {
				t.Errorf("address %q, online %t: want %q, %t",
					after.Status.Address, after.Status.Online, c.wantAddress, c.wantOnline)
			}
			untouched := c.name == "moved" || c.name == "already offline"
			if untouched && after.ResourceVersion != before.ResourceVersion {
				t.Error("the device was written although another writer had settled it")
			}
			if st := statusOf(t, s, "aabbccddee56"); !st.Online {
				t.Error("a device at another address must stay online")
			}
		})
	}
}

// A device that was deleted after the list is not an error.
func TestMarkDisplacedDeletedDevice(t *testing.T) {
	ctx := context.Background()
	s := newTestSweeper(t)
	mustRecord(t, s, time.Now(), answer(addrA, "AABBCCDDEE58"))
	var known shellyv1alpha1.ShellyDeviceList
	if err := s.Client.List(ctx, &known, client.InNamespace(s.Namespace)); err != nil {
		t.Fatal(err)
	}
	if err := s.Client.Delete(ctx, known.Items[0].DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if err := markDisplaced(ctx, s.Client, known.Items, map[string]string{"aabbccddee59": addrA}); err != nil {
		t.Errorf("err = %v, want none", err)
	}
}

// swapClient keeps the initial object in the cache while a concurrent
// status update changes the version stored by the API server.
type swapClient struct {
	client.Client
	initial shellyv1alpha1.ShellyDevice
}

func (c *swapClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key == client.ObjectKeyFromObject(&c.initial) {
		c.initial.DeepCopyInto(obj.(*shellyv1alpha1.ShellyDevice))
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *swapClient) Status() client.SubResourceWriter {
	return swapWriter{SubResourceWriter: c.Client.Status(), source: c}
}

type swapWriter struct {
	client.SubResourceWriter
	source *swapClient
}

func (w swapWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if dev, ok := obj.(*shellyv1alpha1.ShellyDevice); ok && dev.Name == w.source.initial.Name && dev.Status.Address == addrB {
		if err := changeStatus(ctx, w.source.Client, client.ObjectKeyFromObject(dev), func(st *shellyv1alpha1.ShellyDeviceStatus) {
			st.AvailableFirmware = "next"
		}); err != nil {
			return err
		}
	}
	return w.SubResourceWriter.Update(ctx, obj, opts...)
}

func TestRecordSwapWithOneStatusConflict(t *testing.T) {
	ctx := context.Background()
	s := newTestSweeper(t)
	now := time.Now()
	const first, second = "aabbccddee5a", "aabbccddee5b"
	mustRecord(t, s, now, answer(addrA, first), answer(addrB, second))
	cached := &swapClient{Client: s.Client}
	key := client.ObjectKey{Namespace: s.Namespace, Name: first}
	if err := s.Client.Get(ctx, key, &cached.initial); err != nil {
		t.Fatal(err)
	}
	s.Client = cached
	err := s.record(ctx, now.Add(time.Minute), []Found{answer(addrB, first), answer(addrA, second)})
	s.Client = cached.Client
	if err == nil {
		t.Error("expected the move conflict to be reported")
	}
	if st := statusOf(t, s, first); st.Online || st.Address != addrA || st.AvailableFirmware != "next" {
		t.Errorf("expected the previous occupant offline with concurrent change preserved, got %+v", st)
	}
	if st := statusOf(t, s, second); !st.Online || st.Address != addrA {
		t.Errorf("expected the completed move to stay online, got %+v", st)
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

func TestDisplacedByUnrecordedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		found []Found
	}{
		{"at capacity", []Found{answer(addrA, "new")}},
		{"ambiguous", []Found{answer(addrA, "new"), answer(addrB, "new")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSweeper(t)
			now := time.Now()
			mustRecord(t, s, now, answer(addrA, "previous"))
			if len(tc.found) == 1 {
				s.total = 1
			}
			if err := s.record(context.Background(), now.Add(time.Minute), tc.found); err == nil {
				t.Fatal("expected the replacement to be skipped")
			}
			st := statusOf(t, s, "previous")
			if st.Online || st.LastSeen == nil || st.LastSeen.Unix() != now.Unix() {
				t.Errorf("expected offline with original lastSeen, got %+v", st)
			}
			if got := deviceNames(t, s); !slices.Equal(got, []string{"previous"}) {
				t.Errorf("unexpected devices: %v", got)
			}
		})
	}
}

func TestPerSweepLimitStillDisplaces(t *testing.T) {
	s := newTestSweeper(t)
	s.newPerSweep = 1
	now := time.Now()
	mustRecord(t, s, now, answer(addrB, "previous"))
	found := []Found{answer(addrB, "new"), answer(addrA, "first")}
	if err := s.record(t.Context(), now.Add(time.Minute), found); err == nil {
		t.Fatal("expected the per-sweep creation limit")
	}
	if statusOf(t, s, "previous").Online || !slices.Equal(deviceNames(t, s), []string{"first", "previous"}) {
		t.Fatal("expected old occupant offline and new object deferred")
	}
}

func TestDiscoveryRemembersAuth(t *testing.T) {
	s := newTestSweeper(t)
	name := strings.Repeat("d", 12)
	f := answer(addrA, name)
	f.Info.AuthEnabled = true
	mustRecord(t, s, time.Now(), f)
	f.Info.AuthEnabled = false
	for range 2 {
		mustRecord(t, s, time.Now(), f)
		st := statusOf(t, s, name)
		if st.AuthEnabled || !shellyv1alpha1.AuthRequired(&st) {
			t.Fatal("the latest observation must not erase enrollment")
		}
	}
}

func TestConflictingClaimsEmitOneWarning(t *testing.T) {
	name := strings.Repeat("c", 12)
	inBothOrders(t, []Found{answer(addrA, name), answer(addrB, name)}, func(t *testing.T, found []Found) {
		s := newTestSweeper(t)
		rec := record.NewFakeRecorder(4)
		s.Recorder = rec
		check := func() {
			t.Helper()
			if s.record(t.Context(), time.Now(), found) == nil || len(rec.Events) != 1 {
				t.Fatal("expected one conflict event")
			}
			if event := <-rec.Events; !strings.HasPrefix(event, "Warning DiscoveryConflict ") || len(event) > 160 {
				t.Errorf("unexpected warning: %s", event)
			}
		}
		check()
		if len(deviceNames(t, s)) != 0 {
			t.Fatal("ambiguous new device recorded")
		}
		mustRecord(t, s, time.Now(), answer(addrB, name))
		check()
		if statusOf(t, s, name).Address != addrB {
			t.Fatal("recorded address changed")
		}
	})
}

func TestVerifiedFirmwareChangeAfterExpiry(t *testing.T) {
	ctx, now := t.Context(), time.Now().Truncate(time.Second)
	s := newTestSweeper(t)
	name := strings.Repeat("e", 12)
	original := answer(addrA, name)
	original.Info.AuthEnabled = true
	mustRecord(t, s, now, original)
	key := client.ObjectKey{Namespace: s.Namespace, Name: name}
	read := func() *shellyv1alpha1.ShellyDevice {
		t.Helper()
		var dev shellyv1alpha1.ShellyDevice
		if err := s.Client.Get(ctx, key, &dev); err != nil {
			t.Fatal(err)
		}
		return &dev
	}
	dev := read()
	dev.Labels[shellyv1alpha1.LabelRoom] = "room"
	dev.Spec.ProfileRef = "pinned"
	dev.Spec.Approval = &shellyv1alpha1.DeviceApproval{DeviceID: original.Info.ID, Address: addrA}
	if err := s.Client.Update(ctx, dev); err != nil {
		t.Fatal(err)
	}

	changed := answer(addrA, name)
	changed.Info.Model, changed.Info.App, changed.Info.Gen = "next", "PlusPlugUKv2", 3
	later := now.Add(time.Hour)
	reject := func(found ...Found) {
		t.Helper()
		if err := s.record(ctx, later, found); err == nil {
			t.Fatal("expected conflict")
		}
		got := read()
		if shellyv1alpha1.DiscoveryReady(got) || got.Status.LastSeen == nil || !got.Status.LastSeen.Time.Equal(now) ||
			got.Status.App != original.Info.App || got.Labels[shellyv1alpha1.LabelApp] != original.Info.App {
			t.Fatal("conflicting observation affected profile selection or freshness")
		}
	}
	reject(changed)
	if err := markStale(ctx, s.Client, s.Namespace, later.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if read().Status.Online {
		t.Fatal("expected stale device")
	}

	accept := func(address string) {
		t.Helper()
		value, err := json.Marshal(map[string]any{
			"deviceID": changed.Info.ID, "address": address,
			"model": changed.Info.Model, "app": changed.Info.App, "gen": changed.Info.Gen,
		})
		if err != nil {
			t.Fatal(err)
		}
		current := read()
		current.Annotations = map[string]string{acceptDiscovery: string(value)}
		if err := s.Client.Update(ctx, current); err != nil {
			t.Fatal(err)
		}
	}
	accept(addrB)
	reject(changed)
	accept(addrA)
	reject(changed, answer(addrB, name))
	mustRecord(t, s, later, changed)
	got := read()
	if got.UID != dev.UID || !reflect.DeepEqual(got.Spec, dev.Spec) || got.Labels[shellyv1alpha1.LabelRoom] != "room" {
		t.Fatal("lost the original object, spec or registry labels")
	}
	if got.Status.AuthEnabled || !shellyv1alpha1.AuthRequired(&got.Status) {
		t.Fatal("expected the new observation to retain the enrollment requirement")
	}
	if !got.Status.Online || got.Status.LastSeen == nil || !got.Status.LastSeen.Time.Equal(later) ||
		!shellyv1alpha1.DiscoveryReady(got) || got.Status.Model != changed.Info.Model ||
		got.Status.App != changed.Info.App || got.Status.Gen != 3 || got.Annotations[acceptDiscovery] != "" {
		t.Fatal("verified firmware change did not converge")
	}
	if err := s.record(ctx, later, []Found{original}); err == nil {
		t.Fatal("acceptance was reused for a different change")
	}
	mustRecord(t, s, later, changed)
	if !shellyv1alpha1.DiscoveryReady(read()) {
		t.Fatal("recorded identity did not recover automatically")
	}
}

func TestWaitForOneDiscoveryIdentity(t *testing.T) {
	s := newTestSweeper(t)
	now := time.Now()
	name := strings.Repeat("f", 12)
	original := answer(addrA, name)
	original.Info.App, original.Info.Model = "", ""
	mustRecord(t, s, now, original)
	app, model := answer(addrA, name), answer(addrA, name)
	app.Info.Model = ""
	model.Info.App = ""
	for _, found := range [][]Found{
		{original, answer(addrB, name)},
		{answer(addrB, name), answer(addrC, name)},
		{app},
		{model},
	} {
		if err := s.record(t.Context(), now.Add(time.Minute), found); err == nil {
			t.Fatal("expected a discovery conflict")
		}
		var dev shellyv1alpha1.ShellyDevice
		key := client.ObjectKey{Namespace: s.Namespace, Name: name}
		if err := s.Client.Get(t.Context(), key, &dev); err != nil {
			t.Fatal(err)
		}
		if shellyv1alpha1.DiscoveryReady(&dev) || dev.Status.App != "" || dev.Status.Model != "" || dev.Status.Address != addrA {
			t.Fatal("expected matching to wait and the recorded identity to stay in place")
		}
		now = now.Add(2 * time.Minute)
		mustRecord(t, s, now, original)
		dev = shellyv1alpha1.ShellyDevice{}
		if err := s.Client.Get(t.Context(), key, &dev); err != nil {
			t.Fatal(err)
		}
		if !shellyv1alpha1.DiscoveryReady(&dev) {
			t.Fatal("expected a single matching observation to restore readiness")
		}
	}
}

// The positive answer was collected before the disable, but record reads
// the new object after the remaining probes finish.
func TestDelayedSweepAfterAuthDisable(t *testing.T) {
	s := newTestSweeper(t)
	name := strings.Repeat("a", 12)
	f := answer(addrA, name)
	f.Info.AuthEnabled = true
	mustRecord(t, s, time.Now().Add(-time.Minute), f)
	dev := &shellyv1alpha1.ShellyDevice{}
	key := client.ObjectKey{Namespace: s.Namespace, Name: name}
	if err := s.Client.Get(t.Context(), key, dev); err != nil {
		t.Fatal(err)
	}
	shellyv1alpha1.ConfirmAuthDisabled(dev)
	if err := s.Client.Status().Update(t.Context(), dev); err != nil {
		t.Fatal(err)
	}
	disabled := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionAuthRequired)
	if disabled == nil || disabled.LastTransitionTime.IsZero() {
		t.Fatal("expected a recorded auth transition")
	}
	at := disabled.LastTransitionTime.Truncate(time.Second)
	for _, started := range []time.Time{at.Add(-time.Second), at.Add(time.Millisecond)} {
		mustRecord(t, s, started, f)
		st := statusOf(t, s, name)
		if st.AuthEnabled || shellyv1alpha1.AuthRequired(&st) {
			t.Fatal("an earlier sweep restored enrollment")
		}
	}
	mustRecord(t, s, at.Add(time.Second), f)
	f.Info.AuthEnabled = false
	mustRecord(t, s, at.Add(2*time.Second), f)
	st := statusOf(t, s, name)
	if st.AuthEnabled || !shellyv1alpha1.AuthRequired(&st) {
		t.Fatal("expected a subsequent observation to establish enrollment again")
	}
}
