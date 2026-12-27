package shelly

import (
	"context"
	"fmt"
	"net/http"
)

// Probe fetches device identity via GET /shelly. It needs no auth and is
// cheap, which is what makes subnet-sweep discovery viable. hc may be nil
// (http.DefaultClient); pass a client with a short Timeout when sweeping.
// Redirects are not followed, whatever hc says: a 3xx answer is an error.
func Probe(ctx context.Context, hc *http.Client, host string) (*DeviceInfo, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/shelly", nil)
	if err != nil {
		return nil, err
	}
	resp, err := doRequest(withoutRedirects(hc), req)
	if err != nil {
		return nil, fmt.Errorf("shelly: probe %s: %w", host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("shelly: probe %s: unexpected status %s", host, resp.Status)
	}
	var info DeviceInfo
	if err := decodeReply(resp.Body, maxProbeReplyBytes, &info); err != nil {
		return nil, fmt.Errorf("shelly: probe %s: decode: %w", host, err)
	}
	return &info, nil
}
