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
		shelly.NewDeviceClient(addr, "", pw, srv.Client()),
		shelly.NewDeviceClient(addr, "", "", srv.Client()),
	} {
		if _, ok := errors.AsType[*shelly.AuthError](c.Call(t.Context(), "Shelly.GetConfig", nil, nil)); !ok {
			t.Fatal("expected identity error")
		}
	}
	if sent.Load() != 0 {
		t.Fatal("unexpected request")
	}
}
