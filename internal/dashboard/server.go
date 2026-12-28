// Package dashboard serves the operator's read-only web UI: fleet state,
// per-device drift detail, and profile matching. It never writes to
// devices or the cluster -- git is the only write path. Secret values are
// never rendered. The dashboard has no sign-in of its own; put it behind
// a proxy that has one, or limit who can reach it with a NetworkPolicy.
package dashboard

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
)

//go:embed templates/*.html
var tmplFS embed.FS

var fleetTmpl = template.Must(template.ParseFS(tmplFS, "templates/layout.html", "templates/fleet.html"))

// Match the controller worker count for simultaneous live reads per replica.
const maxLiveReads = 4

// Server is the dashboard. It implements manager.Runnable and runs on
// every replica (read-only; no leader election needed).
type Server struct {
	Client       client.Client // cached
	Reader       client.Reader // uncached (name map, secrets)
	HTTP         *http.Client  // device RPC for the detail view; nil = 10s default
	Namespace    string
	NameMapName  string
	RegistryName string
	// DevicePolicy is that of the device controller.
	DevicePolicy fleet.DevicePolicy
	Addr         string // listen address, e.g. ":8090"
	// AllowedHosts are the host names the dashboard answers to, next to
	// loopback. Empty turns the check off.
	AllowedHosts []string

	liveOnce sync.Once
	live     chan struct{}
}

// tryLiveRead returns a release function, or nil when all slots are busy.
func (s *Server) tryLiveRead() func() {
	s.liveOnce.Do(func() { s.live = make(chan struct{}, maxLiveReads) })
	select {
	case s.live <- struct{}{}:
		return sync.OnceFunc(func() { <-s.live })
	default:
		return nil
	}
}

// NeedLeaderElection: the dashboard serves reads on every replica.
func (s *Server) NeedLeaderElection() bool { return false }

// Start runs the HTTP server until ctx is cancelled.
func (s *Server) Start(ctx context.Context) error {
	srv := &http.Server{Addr: s.Addr, Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	logf.FromContext(ctx).WithName("dashboard").Info("serving", "addr", s.Addr, "allowedHosts", s.AllowedHosts)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleFleet)
	mux.HandleFunc("GET /device/{name}", s.handleDevice)
	mux.HandleFunc("GET /profiles", s.handleProfiles)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if !hostAllowed(r.Host, s.AllowedHosts) {
			http.Error(w, "This host name is not in the list of allowed hosts.", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// Only the operation, error type and the same opaque reference used on the page reach the log.
func diagnostic(operation string, err error) string {
	ref := rand.Text()[:12]
	logf.Log.WithName("dashboard").Info(operation, "reference", ref, "type", fmt.Sprintf("%T", err))
	return operation + " (reference " + ref + ")"
}

type fleetRow struct {
	Object, Name, Room, Type, Model, Address, Profile, Sync, SyncClass, Drift, Update string
	Online                                                                            bool
}

func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	var devs shellyv1alpha1.ShellyDeviceList
	if err := s.Client.List(r.Context(), &devs, client.InNamespace(s.Namespace)); err != nil {
		http.Error(w, diagnostic("Could not read the fleet.", err), http.StatusInternalServerError)
		return
	}
	rows := make([]fleetRow, 0, len(devs.Items))
	for i := range devs.Items {
		d := &devs.Items[i]
		state, class := syncState(d)
		name := d.Spec.DisplayName
		if name == "" {
			name = d.Status.DeviceName
		}
		rows = append(rows, fleetRow{
			Object: d.Name, Name: name, Model: d.Status.Model, Address: d.Status.Address,
			Room:   d.Labels[shellyv1alpha1.LabelRoom],
			Type:   d.Labels[shellyv1alpha1.LabelAppliance],
			Online: d.Status.Online, Profile: d.Status.MatchedProfile,
			Sync: state, SyncClass: class, Drift: strings.Join(d.Status.DriftedSections, ", "),
			Update: d.Status.AvailableFirmware,
		})
	}
	sort.Slice(rows, func(a, b int) bool { return rows[a].Object < rows[b].Object })
	render(w, fleetTmpl, map[string]any{"Devices": rows})
}

// syncState summarizes the InSync condition as label + pill class.
func syncState(d *shellyv1alpha1.ShellyDevice) (string, string) {
	c := meta.FindStatusCondition(d.Status.Conditions, shellyv1alpha1.ConditionInSync)
	if c == nil {
		return "unknown", "unk"
	}
	switch c.Status {
	case metav1.ConditionTrue:
		return c.Reason, "ok"
	case metav1.ConditionFalse:
		return c.Reason, "bad"
	default:
		return c.Reason, "unk"
	}
}

func render(w http.ResponseWriter, t *template.Template, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Render into a buffer first: once ExecuteTemplate has written part of
	// the page the status is already sent, so a late error could only
	// produce a "superfluous WriteHeader" log line and a truncated page,
	// with the actual cause thrown away.
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {

		http.Error(w, diagnostic("Could not render the page.", err), http.StatusInternalServerError)
		return
	}
	_, _ = buf.WriteTo(w)
}
