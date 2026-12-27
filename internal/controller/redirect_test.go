package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The reconciler's default device client returns a redirect answer as it is.
func TestDefaultDeviceClientDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/shelly" {
					http.Redirect(w, r, "/other", status)
				}
			}))
			defer srv.Close()

			resp, err := (&ShellyDeviceReconciler{}).rpcHTTPClient().Get(srv.URL + "/shelly")
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != status {
				t.Errorf("status = %d, want %d", resp.StatusCode, status)
			}
		})
	}
}
