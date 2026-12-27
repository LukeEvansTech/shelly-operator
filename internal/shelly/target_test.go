package shelly_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly/shellytest"
)

func TestIdentityBeforeRetriesAndCachedHeaders(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var probes, posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet {
					if req.Header.Get("Authorization") != "" {
						t.Error("probe carried a header")
					}
					n := probes.Add(1)
					if n == 1 || (status == http.StatusOK && n == 2) {
						_, _ = w.Write([]byte(`{"id":"expected","mac":"unit"}`))
					} else if status == http.StatusTooManyRequests {
						_, _ = w.Write([]byte(`{"id":"other","mac":"unit"}`))
					} else {
						_, _ = w.Write([]byte(`{"id":"expected","mac":"changed"}`))
					}
					return
				}
				n := posts.Add(1)
				if status == http.StatusTooManyRequests {
					w.WriteHeader(status)
				} else if n == 1 {
					w.Header().Set("WWW-Authenticate", `Digest realm="expected", nonce="test"`)
					w.WriteHeader(http.StatusUnauthorized)
				} else {
					_, _ = w.Write([]byte(`{"id":1,"result":{}}`))
				}
			}))
			defer srv.Close()
			c := shelly.NewClient(hostOf(srv.URL), shelly.WithIdentity("unit", "expected"),
				shelly.WithPassword(strings.Repeat("p", 8)), shelly.WithRetryDelay(time.Millisecond))
			want := int32(1)
			if status == http.StatusOK {
				if _, err := c.GetConfig(t.Context()); err != nil {
					t.Fatal(err)
				}
				want++
			}
			if _, err := c.GetConfig(t.Context()); err == nil || !c.IdentityChanged() || posts.Load() != want {
				t.Fatal("identity change should stop the next send")
			}
		})
	}
}

func TestWifiRequiresChallengedReadAfterEnrollment(t *testing.T) {
	pw := strings.Repeat("x", 8)
	for _, enroll := range []bool{false, true} {
		d := &shellytest.Device{ID: "device", MAC: "unit", Gen: 2}
		srv := shellytest.New(d)
		c := shelly.NewDeviceClient(hostOf(srv.URL), "unit", d.ID, pw, srv.Client())
		if enroll {
			if err := c.SetAuth(t.Context(), d.ID, pw); err != nil {
				t.Fatal(err)
			}
		} else {
			c.RequireAuth()
		}
		_, err := c.SetConfig(t.Context(), "wifi", map[string]any{})
		srv.Close()
		calls := d.RecordedCalls()
		if enroll {
			if err != nil || len(calls) != 3 || calls[1].Method != "Shelly.GetConfig" ||
				calls[2].Method != "Wifi.SetConfig" || d.Challenges() != 1 {
				t.Fatalf("expected enrollment, challenged read and write: %v", err)
			}
		} else if err == nil || len(calls) != 1 || calls[0].Method != "Shelly.GetConfig" {
			t.Fatal("unexpected write after a read without a challenge")
		}
	}
}
