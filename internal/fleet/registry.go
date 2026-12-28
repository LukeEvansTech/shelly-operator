package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

// RegistryEntry holds the per-device metadata parsed from the registry
// ConfigMap. All fields are optional; zero value means absent.
type RegistryEntry struct {
	Name string `json:"name"`
	Room string `json:"room"`
	Type string `json:"type"`
	Note string `json:"note"`

	// Labels are free-form policy labels, stamped onto the device under
	// LabelRegistryPrefix so ShellyProfile selectors can match on an axis
	// independent of room/type. Keys are used verbatim (invalid ones are
	// skipped); values are sanitized like room/type.
	Labels map[string]string `json:"labels,omitempty"`
}

// ResolveRegistry looks up dev.Name in the registry ConfigMap and returns the
// parsed RegistryEntry. registryName "" disables the registry (returns zero).
// A missing ConfigMap is treated as empty (returns zero, no error). Any other
// read error or JSON parse error is returned so a transient failure cannot
// masquerade as "no entry".
//
// Each call reads the ConfigMap once. A caller that looks up many devices
// reads it with ReadRegistry and uses Registry.Entry for each device.
func ResolveRegistry(ctx context.Context, reader client.Reader, dev *shellyv1alpha1.ShellyDevice, registryName string) (RegistryEntry, error) {
	registry, err := ReadRegistry(ctx, reader, dev.Namespace, registryName)
	if err != nil {
		return RegistryEntry{}, err
	}
	return registry.Entry(dev.Name)
}

// Registry is the content of the registry ConfigMap: one JSON document per
// device object name. The nil Registry has no entries.
type Registry map[string]string

// ReadRegistry reads the registry ConfigMap once. registryName "" disables
// the registry, and a missing ConfigMap is treated as empty (both return nil,
// no error). Any other read error is returned.
func ReadRegistry(ctx context.Context, reader client.Reader, namespace, registryName string) (Registry, error) {
	if registryName == "" || reader == nil {
		return nil, nil
	}
	var cm corev1.ConfigMap
	if err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: registryName}, &cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading registry %s/%s: %w", namespace, registryName, err)
	}
	return cm.Data, nil
}

// Has reports whether the device object called name has an entry. An empty
// value or a JSON null is not an entry. One that cannot be parsed is an error.
func (r Registry) Has(name string) (bool, error) {
	if raw := strings.TrimSpace(r[name]); raw == "" || raw == "null" {
		return false, nil
	}
	if _, err := r.Entry(name); err != nil {
		return false, err
	}
	return true, nil
}

// Entry parses the entry of the device object called name. A device without
// an entry gets the zero RegistryEntry and no error.
func (r Registry) Entry(name string) (RegistryEntry, error) {
	raw := r[name]
	if raw == "" {
		return RegistryEntry{}, nil
	}
	var entry RegistryEntry
	if err := json.Unmarshal([]byte(raw), &entry); err != nil {
		return RegistryEntry{}, fmt.Errorf("parsing registry entry for %s: %w", name, err)
	}
	return entry, nil
}
