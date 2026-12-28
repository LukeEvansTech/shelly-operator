package fleet

import (
	"context"
	"errors"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

// DevicePolicy says what a device needs, next to its approval, before the
// operator manages it. The zero value is PolicyApproved.
type DevicePolicy string

const (
	// PolicyApproved needs the approval alone and uses the password that
	// the profile names.
	PolicyApproved DevicePolicy = "approved"
	// PolicyRegistered also needs an entry in the registry ConfigMap. A
	// password stored under the device's object name goes before the one the
	// profile names.
	PolicyRegistered DevicePolicy = "registered"
	// PolicyOwnPassword is PolicyRegistered without the password that the
	// profile names: each device needs its own.
	PolicyOwnPassword DevicePolicy = "own-password"
)

// ErrNotRegistered: the policy needs a registry entry and there is none.
var ErrNotRegistered = errors.New("device has no entry in the registry")

// ParseDevicePolicy reads the --device-policy flag.
func ParseDevicePolicy(s string) (DevicePolicy, error) {
	switch p := DevicePolicy(s); p {
	case PolicyApproved, PolicyRegistered, PolicyOwnPassword:
		return p, nil
	}
	return "", fmt.Errorf("unknown device policy %q (use %s, %s or %s)",
		s, PolicyApproved, PolicyRegistered, PolicyOwnPassword)
}

// NeedsRegistry reports whether a device needs a registry entry.
func (p DevicePolicy) NeedsRegistry() bool { return p != "" && p != PolicyApproved }

// CheckRegistered returns ErrNotRegistered when the policy needs a registry
// entry and dev has none. A disabled or missing registry has no entries. A
// failed read and an entry that cannot be parsed are errors too, so the
// caller sends nothing until the registry can be read.
func CheckRegistered(ctx context.Context, reader client.Reader, dev *shellyv1alpha1.ShellyDevice, registryName string, policy DevicePolicy) error {
	if !policy.NeedsRegistry() {
		return nil
	}
	registry, err := ReadRegistry(ctx, reader, dev.Namespace, registryName)
	if err != nil {
		return err
	}
	ok, err := registry.Has(dev.Name)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotRegistered
	}
	return nil
}

// ResolveDevicePassword returns the admin password for dev. With
// PolicyApproved that is ResolvePassword. The other policies look in the same
// Secret for a key equal to the device's object name first, and only
// PolicyRegistered then falls back to the key that the profile names. An
// empty value is an error, so that it cannot stand in for either password.
func ResolveDevicePassword(ctx context.Context, reader client.Reader, dev *shellyv1alpha1.ShellyDevice, auth *shellyv1alpha1.AuthSection, policy DevicePolicy) (string, error) {
	if !policy.NeedsRegistry() {
		return ResolvePassword(ctx, reader, dev.Namespace, auth)
	}
	if auth == nil || auth.PasswordSecretRef == nil {
		if policy == PolicyRegistered {
			return "", nil
		}
		return "", errors.New("device password requires spec.config.auth.passwordSecretRef")
	}
	if reader == nil {
		return "", errors.New("device password requires a direct reader")
	}
	ref := auth.PasswordSecretRef
	keys := []string{dev.Name}
	if policy == PolicyRegistered {
		keys = append(keys, ref.Key)
	}
	password, err := secretValue(ctx, reader, dev.Namespace, ref.Name, "device password", keys...)
	if err != nil {
		return "", err
	}
	if password == "" {
		return "", fmt.Errorf("device password: secret %s/%s has an empty value under the selected key", dev.Namespace, ref.Name)
	}
	return password, nil
}
