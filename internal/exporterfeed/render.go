// Package exporterfeed renders and maintains the ConfigMap that
// shelly_exporter consumes, replacing the old discover-script ->
// 1Password inventory pipeline.
package exporterfeed

import (
	"maps"
	"slices"

	"sigs.k8s.io/yaml"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

// Options are the non-inventory parts of shelly_exporter's config file.
type Options struct {
	ListenAddress        string
	Debug                bool
	DeviceUpdateInterval int
}

type exporterConfig struct {
	ListenAddress        string           `json:"listenAddress"`
	Debug                bool             `json:"debug"`
	DeviceUpdateInterval int              `json:"deviceUpdateInterval"`
	Devices              []exporterDevice `json:"devices"`
}

type exporterDevice struct {
	Host             string `json:"host"`
	ExpectedDeviceID string `json:"expectedDeviceID"`
}

// RenderConfig produces shelly_exporter's config.yaml for online, approved
// devices, sorted by address for deterministic output (no spurious
// ConfigMap updates).
func RenderConfig(devs []shellyv1alpha1.ShellyDevice, opts Options) (string, error) {
	// An address with conflicting online identities stays out of the
	// inventory until discovery settles it, regardless of list order.
	observed := make(map[string]string)
	approved := make(map[string]string)
	for i := range devs {
		dev := &devs[i]
		addr, id := dev.Status.Address, dev.Status.DeviceID
		if !dev.Status.Online || addr == "" {
			continue
		}
		if prev, ok := observed[addr]; ok && prev != id {
			observed[addr] = ""
		} else {
			observed[addr] = id
		}
		// Discovery may retain the approved pair during a conflict.
		// Wait for the same settled identity as the live dashboard.
		if fleet.Approved(dev) && shellyv1alpha1.DiscoveryReady(dev) {
			approved[addr] = dev.Spec.Approval.DeviceID
		}
	}
	hosts := slices.Sorted(maps.Keys(approved))
	cfg := exporterConfig{
		ListenAddress:        opts.ListenAddress,
		Debug:                opts.Debug,
		DeviceUpdateInterval: opts.DeviceUpdateInterval,
		Devices:              make([]exporterDevice, 0, len(hosts)),
	}
	for _, h := range hosts {
		if observed[h] == approved[h] {
			cfg.Devices = append(cfg.Devices, exporterDevice{Host: h, ExpectedDeviceID: approved[h]})
		}
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
