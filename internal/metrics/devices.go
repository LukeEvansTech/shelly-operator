/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package metrics implements Prometheus collectors for fleet-health observability.
package metrics

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

// registryReadTimeout bounds the registry read of one scrape. It stays below
// Prometheus' default scrape timeout of 10s, so a slow API server costs the
// scrape a fresh registry and not its samples.
const registryReadTimeout = 5 * time.Second

// maxReportedNameLength is the longest self-reported device name that is used
// as a label value, in characters. A longer one is shortened.
const maxReportedNameLength = 64

// deviceLabels identify a device on every series.
var deviceLabels = []string{"mac", "name", "room", "appliance"}

// Metric descriptions shared across all Collect calls (created once).
var (
	descRegistryRead = prometheus.NewDesc(
		"shelly_registry_read_success",
		"1 if the configured registry was read successfully this scrape, 0 if using fallback data",
		nil, nil,
	)

	descRegisteredReady = prometheus.NewDesc(
		"shelly_registered_device_ready",
		"1 if the registered device is present, online and reports auth enabled, 0 otherwise",
		deviceLabels, nil,
	)

	descRegisteredAuth = prometheus.NewDesc(
		"shelly_registered_device_auth_enabled",
		"1 if the online registered device reports auth enabled, 0 otherwise",
		deviceLabels, nil,
	)

	descOnline = prometheus.NewDesc(
		"shelly_device_online",
		"1 if the device is online (answers discovery sweeps), 0 otherwise",
		deviceLabels, nil,
	)

	descInSync = prometheus.NewDesc(
		"shelly_device_in_sync",
		"1 if the device InSync condition is True, 0 otherwise",
		deviceLabels, nil,
	)

	// shelly_device_in_sync reads 0 both for a device that has drifted and for
	// one whose config could not be read. This series tells the two apart.
	descInSyncReason = prometheus.NewDesc(
		"shelly_device_in_sync_reason",
		"Always 1; status and reason carry the device InSync condition. Absent until the condition is first set",
		[]string{"mac", "name", "room", "appliance", "status", "reason"}, nil,
	)

	descUpdateAvailable = prometheus.NewDesc(
		"shelly_device_update_available",
		"1 if a firmware update is available for the device, 0 otherwise",
		deviceLabels, nil,
	)

	// Deliberately its own series rather than something folded into
	// shelly_device_in_sync: a device pending a restart reports its config as
	// already written, so it is in sync AND not yet doing what was asked.
	// Without this the state is invisible -- the operator's RestartRequired
	// Event expires within the hour, long before anyone reboots the device.
	descRestartRequired = prometheus.NewDesc(
		"shelly_device_restart_required",
		"1 if the device reports a setting that needs a restart to take effect, 0 otherwise",
		deviceLabels, nil,
	)

	// The operator's own Shelly.Update was refused and the same version is
	// still pending. Without this a refusal is readable only on
	// status.lastFirmwareUpdate, and the only alert is the 24h
	// pending-firmware one -- the silent failure the operator-driven update
	// exists to end.
	descFirmwareUpdateRefused = prometheus.NewDesc(
		"shelly_device_firmware_update_refused",
		"1 if the operator's last Shelly.Update was refused and that version is still pending, 0 otherwise",
		deviceLabels, nil,
	)
)

// DeviceCollector is a prometheus.Collector that emits per-device fleet-health
// gauges by listing ShellyDevice CRs on every scrape. Using a collector (rather
// than per-reconcile gauge.Set calls) avoids stale series when devices are
// deleted and eliminates per-reconcile metric churn.
type DeviceCollector struct {
	reader client.Reader
	// registryReader performs the registry ConfigMap read uncached so the
	// manager's cache never starts a cluster-wide ConfigMap informer (the
	// repo's other ConfigMap reads follow the same convention).
	registryReader client.Reader
	namespace      string
	registryName   string

	// mu guards the snapshot and read order. Ignore late completions
	// when a newer scrape already obtained a successful result.
	mu          sync.Mutex
	started     uint64
	lastSuccess uint64
	// lastRegistry is the result of the last successful registry read. It
	// keeps the labels stable while the registry cannot be read.
	lastRegistry fleet.Registry
}

// NewDeviceCollector returns a DeviceCollector that lists devices from reader
// restricted to namespace. registryName is the device-registry ConfigMap used
// to resolve the friendly name/room/appliance labels ("" disables registry
// resolution, leaving name to the on-device name / MAC fallback). It is read
// from registryReader, once per scrape; pass the manager's API reader there.
func NewDeviceCollector(reader, registryReader client.Reader, namespace, registryName string) *DeviceCollector {
	return &DeviceCollector{
		reader:         reader,
		registryReader: registryReader,
		namespace:      namespace,
		registryName:   registryName,
	}
}

// Describe implements prometheus.Collector. It sends the descriptors for all
// gauge families to the channel.
func (c *DeviceCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- descRegistryRead
	ch <- descRegisteredReady
	ch <- descRegisteredAuth
	ch <- descOnline
	ch <- descInSync
	ch <- descInSyncReason
	ch <- descUpdateAvailable
	ch <- descRestartRequired
	ch <- descFirmwareUpdateRefused
}

// Collect implements prometheus.Collector. It lists all ShellyDevices in the
// configured namespace and emits one sample per device per metric, except
// shelly_device_in_sync_reason, which needs the InSync condition to exist.
func (c *DeviceCollector) Collect(ch chan<- prometheus.Metric) {
	ctx := context.Background()
	var list shellyv1alpha1.ShellyDeviceList
	if err := c.reader.List(ctx, &list, client.InNamespace(c.namespace)); err != nil {
		// Report a collection error so Prometheus knows the scrape was partial.
		ch <- prometheus.NewInvalidMetric(descOnline, fmt.Errorf("listing ShellyDevices: %w", err))
		return
	}

	registry, fresh := c.readRegistry(ctx)
	if c.registryName != "" && c.registryReader != nil {
		ch <- prometheus.MustNewConstMetric(descRegistryRead, prometheus.GaugeValue, boolToFloat(fresh))
		collectRegistered(ch, registry, list.Items)
	}

	for i := range list.Items {
		dev := &list.Items[i]
		mac, name, room, appliance := labelValues(dev, registry)

		ch <- prometheus.MustNewConstMetric(descOnline, prometheus.GaugeValue,
			boolToFloat(dev.Status.Online), mac, name, room, appliance)

		ch <- prometheus.MustNewConstMetric(descInSync, prometheus.GaugeValue,
			boolToFloat(meta.IsStatusConditionTrue(dev.Status.Conditions, shellyv1alpha1.ConditionInSync)),
			mac, name, room, appliance)

		if c := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionInSync); c != nil {
			ch <- prometheus.MustNewConstMetric(descInSyncReason, prometheus.GaugeValue,
				1, mac, name, room, appliance, string(c.Status), c.Reason)
		}

		ch <- prometheus.MustNewConstMetric(descUpdateAvailable, prometheus.GaugeValue,
			boolToFloat(dev.Status.AvailableFirmware != ""), mac, name, room, appliance)

		ch <- prometheus.MustNewConstMetric(descRestartRequired, prometheus.GaugeValue,
			boolToFloat(dev.Status.RestartRequired), mac, name, room, appliance)

		ch <- prometheus.MustNewConstMetric(descFirmwareUpdateRefused, prometheus.GaugeValue,
			boolToFloat(updateRefused(dev)), mac, name, room, appliance)
	}
}

// collectRegistered joins by object name, including entries discovery has
// never observed. Use registry labels even when a device disappears.
func collectRegistered(ch chan<- prometheus.Metric, registry fleet.Registry, devices []shellyv1alpha1.ShellyDevice) {
	online := make(map[string]bool, len(devices))
	for i := range devices {
		dev := &devices[i]
		if dev.Status.Online {
			online[dev.Name] = dev.Status.AuthEnabled
		}
	}
	for key := range registry {
		entry, err := registry.Entry(key)
		if err != nil {
			entry = fleet.RegistryEntry{}
		}
		name := entry.Name
		if name == "" {
			name = key
		}
		auth, present := online[key]
		ch <- prometheus.MustNewConstMetric(descRegisteredReady, prometheus.GaugeValue,
			boolToFloat(present && auth), key, name, entry.Room, entry.Type)
		if present {
			ch <- prometheus.MustNewConstMetric(descRegisteredAuth, prometheus.GaugeValue,
				boolToFloat(auth), key, name, entry.Room, entry.Type)
		}
	}
}

// updateRefused reports a refusal that still matters: the last attempt was
// refused AND its target is still the pending version. A refusal for a
// version that has since been installed or superseded reads 0.
func updateRefused(dev *shellyv1alpha1.ShellyDevice) bool {
	a := dev.Status.LastFirmwareUpdate
	return a != nil && a.Refused && a.Target != "" && a.Target == dev.Status.AvailableFirmware
}

// readRegistry returns the registry entries for one scrape. When the read
// fails it returns the last registry that was read, which is empty before the
// first successful read, rather than failing the scrape. A missing ConfigMap is
// a successful read of an empty registry, so it replaces the kept one.
func (c *DeviceCollector) readRegistry(ctx context.Context) (fleet.Registry, bool) {
	ctx, cancel := context.WithTimeout(ctx, registryReadTimeout)
	defer cancel()

	c.mu.Lock()
	c.started++
	seq := c.started
	c.mu.Unlock()

	// Read outside the lock so a slow read does not hold up other scrapes.
	registry, err := fleet.ReadRegistry(ctx, c.registryReader, c.namespace, c.registryName)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil && seq > c.lastSuccess {
		c.lastSuccess = seq
		c.lastRegistry = registry
	}
	return c.lastRegistry, err == nil
}

// labelValues returns the mac, name, room and appliance label values for a
// device.
//
//	mac:       status.MAC if set, otherwise the object name (lowercased MAC).
//	name:      spec.displayName, else the registry name, else the on-device
//	           name (status.DeviceName, its first 64 characters), else the
//	           object name. Resolving from the registry means
//	           offline/never-named devices still get a friendly name -- which
//	           is exactly when alerts need it.
//	room:      the registry entry's room (unsanitized, e.g. "Master Bedroom").
//	appliance: the registry entry's type (e.g. "sonos"). Both "" when unset.
//
// An entry that cannot be parsed degrades gracefully to the empty entry (name
// falls back to the on-device name / MAC) rather than failing the scrape.
func labelValues(dev *shellyv1alpha1.ShellyDevice, registry fleet.Registry) (mac, name, room, appliance string) {
	mac = dev.Status.MAC
	if mac == "" {
		mac = dev.Name
	}

	entry, err := registry.Entry(dev.Name)
	if err != nil {
		entry = fleet.RegistryEntry{}
	}

	name = dev.Spec.DisplayName
	if name == "" {
		name = entry.Name
	}
	if name == "" {
		name = shortenName(dev.Status.DeviceName)
	}
	if name == "" {
		name = dev.Name
	}

	return mac, name, entry.Room, entry.Type
}

// shortenName returns the first maxReportedNameLength characters of name.
func shortenName(name string) string {
	if utf8.RuneCountInString(name) <= maxReportedNameLength {
		return name
	}
	return string([]rune(name)[:maxReportedNameLength])
}

// boolToFloat converts a bool to a Prometheus gauge value.
func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
