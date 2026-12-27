package shelly

import (
	"net/http"
	"time"
)

// NewHTTPClient returns an HTTP client for requests to a device. It gives up
// after timeout and does not follow redirects: a 3xx answer is returned to
// the caller as it is, and Probe and Client.Call report it as an error.
func NewHTTPClient(timeout time.Duration) *http.Client {
	return withoutRedirects(&http.Client{Timeout: timeout})
}

// withoutRedirects returns a copy of hc that does not follow redirects. The
// copy shares hc's Transport, and hc itself is left as it was.
func withoutRedirects(hc *http.Client) *http.Client {
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &c
}
