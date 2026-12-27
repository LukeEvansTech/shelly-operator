package shelly_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestCallWithDigestAuth(t *testing.T) {
	d := &shellytest.Device{ID: "dev1", MAC: "AABBCCDDEEFF", Gen: 2, Password: "hunter2"}
	srv := shellytest.New(d)
	defer srv.Close()

	c := shelly.NewClient(hostOf(srv.URL), shelly.WithIdentity(strings.ToLower(d.MAC), d.ID), shelly.WithPassword("hunter2"))
	for i := range 2 { // second call must reuse the cached challenge
		var got shelly.DeviceInfo
		if err := c.Call(context.Background(), "Shelly.GetDeviceInfo", nil, &got); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if d.Challenges() != 1 {
		t.Errorf("Challenges() = %d, want 1 (challenge should be cached)", d.Challenges())
	}
	if len(d.RecordedCalls()) != 2 {
		t.Errorf("authorized calls = %d, want 2", len(d.RecordedCalls()))
	}
}

func TestCallWrongPassword(t *testing.T) {
	srv := shellytest.New(&shellytest.Device{ID: "dev1", MAC: "unit", Gen: 2, Password: "right"})
	defer srv.Close()

	c := shelly.NewClient(hostOf(srv.URL), shelly.WithIdentity("unit", "dev1"), shelly.WithPassword("wrong"))
	err := c.Call(context.Background(), "Shelly.GetDeviceInfo", nil, nil)
	if _, ok := errors.AsType[*shelly.AuthError](err); !ok {
		t.Fatalf("expected *AuthError, got %v", err)
	}
}

func TestCallConcurrentDigestAuth(t *testing.T) {
	d := &shellytest.Device{ID: "dev1", MAC: "unit", Gen: 2, Password: "hunter2"}
	srv := shellytest.New(d)
	defer srv.Close()

	c := shelly.NewClient(hostOf(srv.URL), shelly.WithIdentity("unit", "dev1"), shelly.WithPassword("hunter2"))
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.Call(context.Background(), "Shelly.GetDeviceInfo", nil, nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if got := len(d.RecordedCalls()); got != n {
		t.Errorf("authorized calls = %d, want %d", got, n)
	}
}
