package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

type failedRead struct{ client.Client }

func (failedRead) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("synthetic-detail-42")
}
func (failedRead) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("synthetic-detail-42")
}

func TestSafeDashboardResponses(t *testing.T) {
	s := newServer(newNamespace(t))
	broken := &Server{Client: failedRead{}}
	for _, tc := range []struct {
		server *Server
		path   string
		status int
		text   string
	}{
		{s, "/", 200, "No devices to show"},
		{s, "/profiles", 200, "No profiles to show"},
		{s, "/device/absent", 404, "404"},
		{s, "/other", 404, "404"},
		{broken, "/", 500, "reference "},
		{broken, "/profiles", 500, "reference "},
		{broken, "/device/a", 500, "reference "},
	} {
		rec := httptest.NewRecorder()
		tc.server.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s: got %d and cache policy %q", tc.path, rec.Code, rec.Header().Get("Cache-Control"))
		}
		text := rec.Body.String()
		if !strings.Contains(text, tc.text) || strings.Contains(text, "synthetic-detail-42") {
			t.Errorf("%s: unexpected response for %d", tc.path, tc.status)
		}
	}
}

func TestFleetIncludesMobileLabelsAndPause(t *testing.T) {
	rec := httptest.NewRecorder()
	render(rec, fleetTmpl, map[string]any{"Devices": []fleetRow{{Object: "device", Name: strings.Repeat("sample", 90)}}})
	for _, want := range []string{`name="viewport"`, `scope="col"`, `data-label="Device"`, `data-label="Drift"`, "Pause refresh", "prefers-color-scheme"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}
