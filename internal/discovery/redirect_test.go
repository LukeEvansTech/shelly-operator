package discovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A host that answers a probe with a redirect is not a device, even when the
// address it names would give a valid answer.
func TestSweeperDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte(`{"mac":"AABBCCDDEE04","gen":2}`))
			}))
			defer target.Close()
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.Path, status)
			}))
			defer host.Close()

			s := &Sweeper{ExtraHosts: []string{hostOf(host.URL)}}
			if err := s.init(); err != nil {
				t.Fatal(err)
			}
			if s.hc.CheckRedirect == nil {
				t.Error("the sweep client must have a redirect policy")
			}
			if found := probeAll(context.Background(), s.hc, s.targets, s.Concurrency); len(found) != 0 {
				t.Errorf("found %d devices, want none", len(found))
			}
			if hits.Load() != 0 {
				t.Errorf("requests to the second server = %d, want 0", hits.Load())
			}
		})
	}
}
