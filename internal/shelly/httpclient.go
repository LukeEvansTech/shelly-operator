package shelly

import (
	"context"
	"net/http"
	"time"
)

type sendCheckKey struct{}

// WithSendCheck checks each HTTP request in this context, including identity
// probes, challenge replies and retries. A cached client can span many runs.
func WithSendCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, sendCheckKey{}, check)
}

func doRequest(hc *http.Client, req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if check, ok := ctx.Value(sendCheckKey{}).(func(context.Context) error); ok {
		if err := check(ctx); err != nil {
			return nil, err
		}
	}
	return hc.Do(req)
}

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
