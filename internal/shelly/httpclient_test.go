package shelly_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

var redirectStatuses = []int{http.StatusFound, http.StatusTemporaryRedirect}

// serveRedirect starts a device that answers every request with status and
// the address of a second server. It returns the device's host and the number
// of requests that reached the second server, which gives a valid answer to
// both a probe and an RPC.
func serveRedirect(t *testing.T, status int) (string, *atomic.Int32) {
	t.Helper()
	hits := &atomic.Int32{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"id":1,"mac":"AABBCCDDEEFF","result":{"mac":"AABBCCDDEEFF"}}`))
	}))
	t.Cleanup(target.Close)
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, status)
	}))
	t.Cleanup(device.Close)
	return hostOf(device.URL), hits
}

func TestProbeDoesNotFollowRedirects(t *testing.T) {
	clients := map[string]*http.Client{
		"no client":     nil,
		"plain client":  {Timeout: 5 * time.Second},
		"device client": shelly.NewHTTPClient(5 * time.Second),
	}
	for _, status := range redirectStatuses {
		for name, hc := range clients {
			t.Run(http.StatusText(status)+"/"+name, func(t *testing.T) {
				host, hits := serveRedirect(t, status)
				_, err := shelly.Probe(context.Background(), hc, host)
				if err == nil || !strings.Contains(err.Error(), "unexpected status") {
					t.Errorf("err = %v, want an unexpected status", err)
				}
				if hits.Load() != 0 {
					t.Errorf("requests to the second server = %d, want 0", hits.Load())
				}
			})
		}
	}
}

func TestCallDoesNotFollowRedirects(t *testing.T) {
	options := map[string][]shelly.Option{
		"default client": nil,
		"plain client":   {shelly.WithHTTPClient(&http.Client{Timeout: 5 * time.Second})},
	}
	for _, status := range redirectStatuses {
		for name, opts := range options {
			t.Run(http.StatusText(status)+"/"+name, func(t *testing.T) {
				host, hits := serveRedirect(t, status)
				err := shelly.NewClient(host, opts...).Call(context.Background(), "Shelly.GetDeviceInfo", nil, nil)
				statusErr, ok := errors.AsType[*shelly.StatusError](err)
				if !ok {
					t.Fatalf("expected *StatusError, got %v", err)
				}
				if !strings.HasSuffix(statusErr.Status, http.StatusText(status)) {
					t.Errorf("Status = %q, want %q", statusErr.Status, http.StatusText(status))
				}
				if hits.Load() != 0 {
					t.Errorf("requests to the second server = %d, want 0", hits.Load())
				}
			})
		}
	}
}

func TestWithHTTPClientLeavesCallerClientAlone(t *testing.T) {
	hc := &http.Client{Timeout: 5 * time.Second}
	shelly.NewClient("127.0.0.1:1", shelly.WithHTTPClient(hc))
	if hc.CheckRedirect != nil {
		t.Error("the caller's client must not be changed")
	}
}
