package dashboard

import (
	"context"
	"encoding/json"
	"html/template"
	"maps"
	"net/http"
	"regexp"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/drift"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

const redacted = "[redacted]"

var (
	deviceTmpl   = template.Must(template.ParseFS(tmplFS, "templates/layout.html", "templates/device.html"))
	profilesTmpl = template.Must(template.ParseFS(tmplFS, "templates/layout.html", "templates/profiles.html"))
)

type deviceView struct {
	Object, Name, Model, Address, Firmware, AvailableFirmware, Profile, Sync, SyncClass, Message string
	Gen                                                                                          int32
	Online                                                                                       bool
	Findings                                                                                     []drift.Finding
	Desired, Actual                                                                              string
}

func (s *Server) handleDevice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var dev shellyv1alpha1.ShellyDevice
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: r.PathValue("name")}, &dev); err != nil {
		if apierrors.IsNotFound(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, diagnostic("Could not read the device.", err), http.StatusInternalServerError)
		return
	}

	sync, class := syncState(&dev)
	view := deviceView{
		Object: dev.Name, Model: dev.Status.Model, Address: dev.Status.Address,
		Firmware: dev.Status.Firmware, AvailableFirmware: dev.Status.AvailableFirmware,
		Profile: dev.Status.MatchedProfile,
		Gen:     dev.Status.Gen, Online: dev.Status.Online, Sync: sync, SyncClass: class,
	}
	if c := meta.FindStatusCondition(dev.Status.Conditions, shellyv1alpha1.ConditionInSync); c != nil {
		// A controller condition can include upstream error text.
		view.Message = c.Reason
	}
	if !shellyv1alpha1.DiscoveryReady(&dev) {
		view.Message = appendMsg(view.Message, "Waiting for discovery to confirm the device identity and labels.")
		render(w, deviceTmpl, view)
		return
	}

	var profiles shellyv1alpha1.ShellyProfileList
	if err := s.Client.List(ctx, &profiles, client.InNamespace(s.Namespace)); err != nil {
		http.Error(w, diagnostic("Could not read the profiles.", err), http.StatusInternalServerError)
		return
	}
	profile, _ := drift.MatchProfile(&dev, profiles.Items)

	name, nameErr := fleet.ResolveName(ctx, s.Reader, &dev, s.NameMapName, s.RegistryName)
	if nameErr != nil {
		view.Message = appendMsg(view.Message, diagnostic("Name map unavailable.", nameErr))
	}
	view.Name = name

	var release func()
	// Live diff only when reachable, approved and governed by a profile.
	live := dev.Status.Online && fleet.Approved(&dev) && profile != nil
	var entry string
	registered := func(ctx context.Context) error {
		return s.checkLiveDevice(ctx, &dev, &entry)
	}
	if live {
		if err := registered(ctx); err != nil {
			view.Message = appendMsg(view.Message, diagnostic("Registry check failed.", err))
			live = false
		}
	}
	if live {
		if s.DevicePolicy.NeedsRegistry() {
			ctx = shelly.WithSendCheck(ctx, registered)
		}
		release = s.tryLiveRead()
		if release == nil {
			view.Message = appendMsg(view.Message, "Live reads busy. Showing stored status.")
			render(w, deviceTmpl, view)
			return
		}
		defer release()
		// Check the MAC before reading a Secret. The client checks the full
		// identity again after the lookup, immediately before each send.
		if err := fleet.VerifyDevice(ctx, s.HTTP, dev.Status.Address, dev.Status.MAC); err != nil {
			view.Message = appendMsg(view.Message, diagnostic("Device identity check failed.", err))
			live = false
		}
	}
	if live {
		// The first probe can take several seconds.
		if err := registered(ctx); err != nil {
			view.Message = appendMsg(view.Message, diagnostic("Registry check failed.", err))
			render(w, deviceTmpl, view)
			return
		}
		password, pwErr := fleet.ResolveDevicePassword(ctx, s.Reader, &dev, profile.Spec.Config.Auth, s.DevicePolicy)
		if pwErr != nil {
			view.Message = appendMsg(view.Message, diagnostic("Password secret unavailable.", pwErr))
			if s.DevicePolicy.NeedsRegistry() {
				render(w, deviceTmpl, view)
				return
			}
		}
		c := shelly.NewDeviceClient(dev.Spec.Approval.Address, dev.Name, dev.Spec.Approval.DeviceID, password, s.HTTP)
		if shellyv1alpha1.AuthRequired(&dev.Status) {
			c.RequireAuth()
		}
		if actual, err := c.GetConfig(ctx); err == nil {
			desired := drift.Render(profile.Spec.Config, name, actual)
			findings, diffErr := drift.Diff(desired, actual)
			if diffErr != nil {
				view.Message = appendMsg(view.Message, diagnostic("Diff failed.", diffErr))
			} else {
				for i, finding := range findings {
					if secretKeyPattern.MatchString(finding.Section + "." + finding.Path) {
						findings[i].Want, findings[i].Have = redacted, redacted
					} else {
						findings[i].Want, findings[i].Have = redactValue(finding.Want), redactValue(finding.Have)
					}
				}
				view.Findings = findings
			}
			redactedDesired := make(map[string]any, len(desired))
			for k, v := range desired {
				redactedDesired[k] = redactSecrets(v)
			}
			view.Desired = mustJSON(redactedDesired)
			actualTree := map[string]any{}
			for k, raw := range actual {
				var v any
				if err := json.Unmarshal(raw, &v); err == nil {
					actualTree[k] = v
				}
			}
			view.Actual = mustJSON(redactSecrets(actualTree))
		} else {
			view.Message = appendMsg(view.Message, diagnostic("Live config fetch failed.", err))
		}
	}
	if release != nil {
		release()
	}

	render(w, deviceTmpl, view)
}

// Check the same approval and entry for the entire live read.
func (s *Server) checkLiveDevice(ctx context.Context, dev *shellyv1alpha1.ShellyDevice, entry *string) error {
	if !s.DevicePolicy.NeedsRegistry() {
		return nil
	}
	var current shellyv1alpha1.ShellyDevice
	if err := s.Reader.Get(ctx, client.ObjectKeyFromObject(dev), &current); err != nil {
		return err
	}
	if !current.DeletionTimestamp.IsZero() || current.UID != dev.UID || current.Generation != dev.Generation ||
		!current.Status.Online || !fleet.Approved(&current) || !shellyv1alpha1.DiscoveryReady(&current) ||
		current.Status.DeviceID != dev.Status.DeviceID || current.Status.Address != dev.Status.Address ||
		shellyv1alpha1.DeviceObjectName(current.Status.MAC) != dev.Name || !maps.Equal(current.Labels, dev.Labels) {
		return fleet.ErrOtherDevice
	}
	reg, err := fleet.ReadRegistry(ctx, s.Reader, current.Namespace, s.RegistryName)
	if err != nil {
		return err
	}
	ok, err := reg.Has(dev.Name)
	if err != nil {
		return err
	}
	if !ok || (*entry != "" && *entry != reg[dev.Name]) {
		return fleet.ErrNotRegistered
	}
	*entry = reg[dev.Name]
	return nil
}

type profileRow struct {
	Name, Mode string
	Priority   int32
	Matched    int
}

func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var profiles shellyv1alpha1.ShellyProfileList
	if err := s.Client.List(ctx, &profiles, client.InNamespace(s.Namespace)); err != nil {
		http.Error(w, diagnostic("Could not read the profiles.", err), http.StatusInternalServerError)
		return
	}
	var devs shellyv1alpha1.ShellyDeviceList
	if err := s.Client.List(ctx, &devs, client.InNamespace(s.Namespace)); err != nil {
		http.Error(w, diagnostic("Could not read the profiles.", err), http.StatusInternalServerError)
		return
	}
	counts := map[string]int{}
	for i := range devs.Items {
		if !shellyv1alpha1.DiscoveryReady(&devs.Items[i]) {
			continue
		}
		if p, _ := drift.MatchProfile(&devs.Items[i], profiles.Items); p != nil {
			counts[p.Name]++
		}
	}
	rows := make([]profileRow, 0, len(profiles.Items))
	for i := range profiles.Items {
		p := &profiles.Items[i]
		rows = append(rows, profileRow{Name: p.Name, Mode: p.Spec.Mode, Priority: p.Spec.Priority, Matched: counts[p.Name]})
	}
	sort.Slice(rows, func(a, b int) bool { return rows[a].Name < rows[b].Name })
	render(w, profilesTmpl, map[string]any{"Profiles": rows})
}

// secretKeyPattern matches config keys whose values must never render.
// Over-redaction is harmless on a read-only display; future firmware may
// add fields we have not seen.
var secretKeyPattern = regexp.MustCompile(`(?i)pass|token|secret|key`)

// redactSecrets returns a deep copy of m with values of secret-looking
// keys replaced, recursing into nested maps and arrays. The input is not
// mutated.
func redactSecrets(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if secretKeyPattern.MatchString(k) && v != nil {
			out[k] = redacted
			continue
		}
		out[k] = redactValue(v)
	}
	return out
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return redactSecrets(t)
	case []any:
		cp := make([]any, len(t))
		for i, e := range t {
			cp[i] = redactValue(e)
		}
		return cp
	default:
		return v
	}
}

// appendMsg joins display messages without clobbering earlier ones.
func appendMsg(existing, add string) string {
	if existing == "" {
		return add
	}
	return existing + "; " + add
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return diagnostic("Render error.", err)
	}
	return string(b)
}
