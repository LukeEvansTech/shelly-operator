package shelly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// defaultHTTPClient bounds calls to unresponsive devices even when the
// caller forgets a context deadline.
var defaultHTTPClient = NewHTTPClient(10 * time.Second)

// tooManyRequestsRetries is how many times a 429 is retried. Firmware 2.0.0
// answered 429 while its digest nonce table was full and cleared within
// about 5 seconds; without a retry one such answer failed a whole reconcile,
// including the firmware update that would have fixed it.
const tooManyRequestsRetries = 2

const defaultRetryDelay = 5 * time.Second

// Client talks JSON-RPC to one Shelly Gen2+ device at http://<host>/rpc.
// Safe for concurrent use. Digest auth (SHA-256, user "admin") is handled
// transparently when a password is configured.
type Client struct {
	host     string
	hc       *http.Client
	password string
	name     string
	deviceID string
	bound    bool

	requireAuth atomic.Bool
	invalid     atomic.Bool
	changed     atomic.Bool

	retryDelay time.Duration // wait before retrying a 429

	mu   sync.Mutex
	auth *digestState // non-nil once a challenge has been answered
}

// Option configures a Client.
type Option func(*Client)

// WithIdentity binds a client to the expected object and full device ID.
func WithIdentity(name, deviceID string) Option {
	return func(c *Client) { c.name, c.deviceID, c.bound = name, deviceID, true }
}

// NewDeviceClient builds the controller and dashboard client.
func NewDeviceClient(addr, name, deviceID, password string, hc *http.Client) *Client {
	return NewClient(addr, WithIdentity(name, deviceID), WithPassword(password), WithHTTPClient(hc))
}

// WithPassword enables digest auth and requires WithIdentity.
func WithPassword(pw string) Option { return func(c *Client) { c.password = pw } }

// WithHTTPClient overrides the default client (e.g. to set a shorter
// Timeout). A nil hc is ignored. The client uses a copy of hc that does not
// follow redirects.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.hc = withoutRedirects(hc)
		}
	}
}

// WithRetryDelay overrides the wait before a 429 is retried (default 5s).
func WithRetryDelay(d time.Duration) Option { return func(c *Client) { c.retryDelay = d } }

// NewClient creates a client for a device host ("10.32.8.38" or "host:port").
func NewClient(host string, opts ...Option) *Client {
	c := &Client{host: host, hc: defaultHTTPClient}
	for _, o := range opts {
		o(c)
	}
	return c
}

// RPCError is a JSON-RPC error returned by the device.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("shelly rpc error %d: %s", e.Code, e.Message)
}

// AuthError indicates the device rejected our credentials (or requires
// credentials we don't have).
type AuthError struct{ Host string }

func (e *AuthError) Error() string { return "shelly: authentication failed for " + e.Host }

// StatusError is a non-200, non-401 HTTP answer, e.g. 429 when the device's
// digest nonce buffer is exhausted. Like RPCError it means the device heard
// the request and did not act on it.
type StatusError struct {
	Status string
	Body   string
}

func (e *StatusError) Error() string { return "status " + e.Status + ": " + e.Body }

// IsRefusal reports whether err is a definite "the device did not act":
// an RPC error, an auth failure or an HTTP status. A transport error is not
// one -- the request may have been carried out and only the answer lost.
func IsRefusal(err error) bool {
	var rpcErr *RPCError
	var authErr *AuthError
	var statusErr *StatusError
	return errors.As(err, &rpcErr) || errors.As(err, &authErr) || errors.As(err, &statusErr)
}

type rpcRequest struct {
	ID     int64  `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type rpcResponse struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// Call invokes an RPC method and unmarshals its result (result may be nil).
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	if (c.bound || c.password != "") && (c.name == "" || c.deviceID == "") {
		return &AuthError{Host: c.host}
	}
	request := rpcRequest{ID: 1, Method: method, Params: params}
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	secretWrite := method == setAuthMethod || method == "Wifi.SetConfig"
	resp, err := c.postRetrying(ctx, payload, secretWrite)
	if err != nil {
		if authErr, ok := errors.AsType[*AuthError](err); ok {
			return authErr
		}
		return fmt.Errorf("shelly: %s %s: %w", method, c.host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		c.ForgetChallenge()
		return &AuthError{Host: c.host}
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("shelly: %s %s: %w", method, c.host, &StatusError{Status: resp.Status, Body: string(body)})
	}
	var rr rpcResponse
	if err := decodeReply(resp.Body, maxRPCReplyBytes, &rr); err != nil {
		c.invalid.Store(true)
		return fmt.Errorf("shelly: %s %s: decode: %w", method, c.host, err)
	}
	if rr.Error != nil {
		return fmt.Errorf("shelly: %s %s: %w", method, c.host, rr.Error)
	}
	// SetAuth returns an explicit null result on success. A missing
	// result or a reply to a different call cannot confirm the change.
	if method == setAuthMethod && (rr.ID != request.ID || string(rr.Result) != "null") {
		c.invalid.Store(true)
		return fmt.Errorf("shelly: %s %s: unconfirmed auth change", method, c.host)
	}
	if result != nil && len(rr.Result) > 0 {
		if err := json.Unmarshal(rr.Result, result); err != nil {
			return fmt.Errorf("shelly: %s %s: unmarshal result: %w", method, c.host, err)
		}
	}
	return nil
}

// postRetrying is post with a short wait-and-retry on HTTP 429. Anything
// else, including the final 429, is returned to Call as-is.
func (c *Client) postRetrying(ctx context.Context, payload []byte, secretWrite bool) (*http.Response, error) {
	delay := c.retryDelay
	if delay <= 0 {
		delay = defaultRetryDelay
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.post(ctx, payload, secretWrite)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests || attempt >= tooManyRequestsRetries {
			return resp, err
		}
		drain(resp.Body)
		_ = resp.Body.Close()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// post sends the payload, answering one digest challenge if the device
// returns 401 and we have a password (see digest.go).
func (c *Client) post(ctx context.Context, payload []byte, secretWrite bool) (*http.Response, error) {
	resp, err := c.send(ctx, payload, secretWrite)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized || c.password == "" {
		return resp, nil
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	drain(resp.Body)
	_ = resp.Body.Close()
	if err := c.setChallenge(challenge); err != nil {
		return nil, err
	}
	return c.send(ctx, payload, secretWrite)
}

func (c *Client) send(ctx context.Context, payload []byte, secretWrite bool) (*http.Response, error) {
	if c.bound || secretWrite {
		if err := c.beforeSend(ctx, secretWrite); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.host+"/rpc", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	authHeader := c.authHeader()
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	resp, err := doRequest(c.hc, req)
	if err != nil {
		c.invalid.Store(true)
		return nil, err
	}
	if resp.StatusCode == http.StatusOK && authHeader == "" && c.requireAuth.Load() {
		_ = resp.Body.Close()
		c.invalid.Store(true)
		return nil, &AuthError{Host: c.host}
	}
	return resp, nil
}
