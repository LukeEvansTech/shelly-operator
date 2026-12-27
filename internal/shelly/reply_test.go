package shelly_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

const (
	probeReplyLimit = 64 << 10
	rpcReplyLimit   = 1 << 20
)

type replyCase struct {
	name    string
	body    string
	tooLong bool
}

// replyCases builds replies around limit. head and tail are the JSON before
// and after a string value that is padded to reach the wanted size.
func replyCases(head, tail string, limit int) []replyCase {
	padded := func(size int) string {
		return head + strings.Repeat("x", size-len(head)-len(tail)) + tail
	}
	return []replyCase{
		{name: "at the limit", body: padded(limit)},
		{name: "one byte over", body: padded(limit + 1), tooLong: true},
		{name: "far over", body: padded(4 * limit), tooLong: true},
		{name: "short value, long rest", body: head + tail + strings.Repeat(" ", limit), tooLong: true},
	}
}

// serveReply starts a server that answers every request with body and
// returns its host.
func serveReply(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return hostOf(srv.URL)
}

// checkReplyError fails the test unless err is what tc expects.
func checkReplyError(t *testing.T, tc replyCase, limit int, err error) {
	t.Helper()
	if !tc.tooLong {
		if err != nil {
			t.Fatalf("err = %v, want none", err)
		}
		return
	}
	want := fmt.Sprintf("reply is longer than %d bytes", limit)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
}

func TestProbeReplyLimit(t *testing.T) {
	for _, tc := range replyCases(`{"mac":"AABBCCDDEEFF","name":"`, `"}`, probeReplyLimit) {
		t.Run(tc.name, func(t *testing.T) {
			info, err := shelly.Probe(context.Background(), nil, serveReply(t, tc.body))
			checkReplyError(t, tc, probeReplyLimit, err)
			if err == nil && info.MAC != "AABBCCDDEEFF" {
				t.Errorf("MAC = %q", info.MAC)
			}
		})
	}
}

func TestCallReplyLimit(t *testing.T) {
	for _, tc := range replyCases(`{"id":1,"result":{"mac":"AABBCCDDEEFF","name":"`, `"}}`, rpcReplyLimit) {
		t.Run(tc.name, func(t *testing.T) {
			var got shelly.DeviceInfo
			c := shelly.NewClient(serveReply(t, tc.body))
			err := c.Call(context.Background(), "Shelly.GetDeviceInfo", nil, &got)
			checkReplyError(t, tc, rpcReplyLimit, err)
			if err == nil && got.MAC != "AABBCCDDEEFF" {
				t.Errorf("MAC = %q", got.MAC)
			}
			// The device may have acted on the request, so this is no refusal.
			if shelly.IsRefusal(err) {
				t.Errorf("IsRefusal(%v) = true, want false", err)
			}
		})
	}
}

// A 401 or 429 whose body does not end is dropped at the limit, and the
// retry goes ahead on a new connection.
func TestCallRetriesAfterLongErrorReply(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"mac":"unit","id":"dev1"}`))
					return
				}
				if hits.Add(1) > 1 {
					_, _ = w.Write([]byte(`{"id":1,"result":{"mac":"AABBCCDDEEFF"}}`))
					return
				}
				w.Header().Set("WWW-Authenticate", `Digest realm="dev1", nonce="1"`)
				w.WriteHeader(status)
				chunk := bytes.Repeat([]byte("x"), 32<<10)
				for {
					if _, err := w.Write(chunk); err != nil {
						return
					}
				}
			}))
			defer srv.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c := shelly.NewClient(hostOf(srv.URL),
				shelly.WithIdentity("unit", "dev1"), shelly.WithPassword(strings.Repeat("x", 8)), shelly.WithRetryDelay(time.Millisecond))
			if err := c.Call(ctx, "Shelly.GetDeviceInfo", nil, nil); err != nil {
				t.Fatalf("Call after a long %d: %v", status, err)
			}
			if hits.Load() != 2 {
				t.Errorf("requests = %d, want 2", hits.Load())
			}
		})
	}
}
