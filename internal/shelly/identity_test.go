package shelly_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

func TestMissingObjectNameStopsBeforeRPC(t *testing.T) {
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		sent.Add(1)
	}))
	defer srv.Close()
	addr, pw := hostOf(srv.URL), strings.Repeat("a", 8)
	for _, c := range []*shelly.Client{
		shelly.NewClient(addr, shelly.WithPassword(pw)),
		shelly.NewDeviceClient(addr, "", "expected", pw, srv.Client()),
		shelly.NewDeviceClient(addr, "unit", "", pw, srv.Client()),
		shelly.NewDeviceClient(addr, "", "expected", "", srv.Client()),
	} {
		if _, ok := errors.AsType[*shelly.AuthError](c.Call(t.Context(), "Shelly.GetConfig", nil, nil)); !ok {
			t.Fatal("expected identity error")
		}
	}
	if sent.Load() != 0 {
		t.Fatal("unexpected request")
	}
}

func TestApprovedDeviceID(t *testing.T) {
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"mac":"unit","id":"expected"}`))
			return
		}
		sent.Add(1)
		if req.Header.Get("Authorization") != "" {
			t.Error("unexpected signed retry")
		}
		w.Header().Set("WWW-Authenticate", `Digest realm="other", nonce="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	pw := strings.Repeat("a", 8)
	c := shelly.NewDeviceClient(hostOf(srv.URL), "unit", "expected", pw, srv.Client())
	for _, value := range []string{pw, ""} {
		if _, ok := errors.AsType[*shelly.AuthError](c.SetAuth(t.Context(), "other", value)); !ok {
			t.Fatal("expected different ID to stop SetAuth")
		}
	}
	if _, ok := errors.AsType[*shelly.AuthError](c.Call(t.Context(), "Shelly.GetConfig", nil, nil)); !ok {
		t.Fatal("expected different realm to stop retry")
	}
	if sent.Load() != 1 {
		t.Fatal("expected only the first config call")
	}
}
