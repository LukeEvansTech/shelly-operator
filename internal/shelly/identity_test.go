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

func TestDisableRequiresMatchingReply(t *testing.T) {
	for _, body := range []string{
		"", `{}`, `null`, `{"id":1}`, `{"id":1,"result":{}}`, `{"id":1,"result":false}`,
		`{"result":null}`, `{"id":2,"result":null}`, `{"id":1,"result":null}`,
	} {
		t.Run(body, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"mac":"unit","id":"expected","auth_en":true}`))
					return
				}
				switch posts.Add(1) {
				case 1:
					w.Header().Set("WWW-Authenticate", `Digest realm="expected", nonce="test"`)
					w.WriteHeader(http.StatusUnauthorized)
				case 2:
					_, _ = w.Write([]byte(`{"id":1,"result":{}}`))
				default:
					_, _ = w.Write([]byte(body))
				}
			}))
			defer srv.Close()
			c := shelly.NewDeviceClient(hostOf(srv.URL), "unit", "expected", strings.Repeat("p", 8), srv.Client())
			c.RequireAuth()
			err := c.SetAuth(t.Context(), "expected", "")
			confirmed := body == `{"id":1,"result":null}`
			if posts.Load() != 3 || (err == nil) != confirmed || c.RequiresAuth() == confirmed {
				t.Fatalf("unexpected disable outcome: err=%v required=%v", err, c.RequiresAuth())
			}
		})
	}
}

func TestLiveProbeRetiresCachedChallenge(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			if posts.Load() < 2 {
				_, _ = w.Write([]byte(`{"mac":"unit","id":"expected","auth_en":true}`))
			} else {
				_, _ = w.Write([]byte(`{"mac":"unit","id":"expected","auth_en":false}`))
			}
			return
		}
		if posts.Add(1) == 1 {
			w.Header().Set("WWW-Authenticate", `Digest realm="expected", nonce="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"id":1,"result":{}}`))
	}))
	defer srv.Close()
	c := shelly.NewDeviceClient(hostOf(srv.URL), "unit", "expected", strings.Repeat("p", 8), srv.Client())
	if _, err := c.GetConfig(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetConfig(t.Context()); err == nil || !c.Invalid() || !c.RequiresAuth() || posts.Load() != 2 {
		t.Fatal("expected the off report to retire the cached session before another RPC")
	}
}
