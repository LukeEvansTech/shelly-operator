package shelly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// componentMethods maps lowercase component names to their RPC namespace.
// Known components are listed here so their canonical casing is preserved
// (e.g. "MQTT", "BLE"). Keyed components (switch) have dedicated helpers
// because their params carry an instance id.
var componentMethods = map[string]string{
	"sys":   "Sys",
	"wifi":  "Wifi",
	"mqtt":  "MQTT",
	"cloud": "Cloud",
	"ble":   "BLE",
	"ws":    "WS",
}

// switchKeyPrefix starts the component key of every switch ("switch:0").
const switchKeyPrefix = "switch:"

// maxSwitchComponents is the largest number of switches GetConfig accepts
// from one device. Shelly's multi-channel devices have up to four, plus
// those of an add-on. The limit is on the number and not on the id, because
// add-on switches are numbered from 100.
const maxSwitchComponents = 16

type setConfigResult struct {
	RestartRequired bool `json:"restart_required"`
}

// GetConfig returns the device's full configuration keyed by component
// instance ("sys", "wifi", "switch:0", ...), raw so callers can diff or
// decode the sections they manage. A config with more than
// maxSwitchComponents switches, or with a switch key that has no valid id,
// is an error.
func (c *Client) GetConfig(ctx context.Context) (map[string]json.RawMessage, error) {
	var cfg map[string]json.RawMessage
	if err := c.Call(ctx, "Shelly.GetConfig", nil, &cfg); err != nil {
		return nil, err
	}
	if err := checkSwitchKeys(cfg); err != nil {
		return nil, fmt.Errorf("shelly: Shelly.GetConfig %s: %w", c.host, err)
	}
	return cfg, nil
}

// checkSwitchKeys verifies the number and the form of the switch keys in a
// device config. An id must be a plain decimal number ("0", "100"), so that
// each key stands for a different switch.
func checkSwitchKeys(cfg map[string]json.RawMessage) error {
	count, malformed := 0, false
	for key := range cfg {
		id, ok := strings.CutPrefix(key, switchKeyPrefix)
		if !ok {
			continue
		}
		count++
		if n, err := strconv.Atoi(id); err != nil || n < 0 || strconv.Itoa(n) != id {
			malformed = true
		}
	}
	if count > maxSwitchComponents {
		return fmt.Errorf("device reports %d switch components, more than the limit of %d", count, maxSwitchComponents)
	}
	if malformed {
		return errors.New("device reports a switch component without a valid id")
	}
	return nil
}

// SetConfig applies a partial config to a non-keyed component, e.g.
// SetConfig(ctx, "sys", map[string]any{"device": map[string]any{"name": "PDU-01"}}).
// Returns whether the device wants a restart for the change to take effect.
// For components not in componentMethods (e.g. dynamically discovered *_ui
// components), the RPC namespace is derived by uppercasing the component
// name (e.g. "pluguk_ui" -> "PLUGUK_UI"). Shelly method names are
// case-insensitive, so this works for all Gen2+ devices.
func (c *Client) SetConfig(ctx context.Context, component string, config any) (restartRequired bool, err error) {
	ns, ok := componentMethods[component]
	if !ok {
		// Fallback: uppercase the component name as the RPC namespace.
		// Shelly devices accept case-insensitive method names, so
		// PLUGUK_UI.SetConfig works the same as Pluguk_Ui.SetConfig.
		ns = strings.ToUpper(component)
	}
	var res setConfigResult
	err = c.Call(ctx, ns+".SetConfig", map[string]any{"config": config}, &res)
	return res.RestartRequired, err
}

// SetSwitchConfig applies a partial config to one switch instance.
func (c *Client) SetSwitchConfig(ctx context.Context, id int, config any) (restartRequired bool, err error) {
	var res setConfigResult
	err = c.Call(ctx, "Switch.SetConfig", map[string]any{"id": id, "config": config}, &res)
	return res.RestartRequired, err
}
