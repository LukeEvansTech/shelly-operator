package shelly

import (
	"context"

	"github.com/LukeEvansTech/shelly-operator/internal/identity"
)

// RequireAuth remembers prior authentication until an explicit disable.
func (c *Client) RequireAuth() { c.requireAuth.Store(true) }

// RequiresAuth includes authentication learned during a live read.
func (c *Client) RequiresAuth() bool { return c.requireAuth.Load() }

// ForgetChallenge starts the next read without a cached header. The
// requirement for a challenged response survives the network change.
func (c *Client) ForgetChallenge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.auth = nil
}

// Invalid reports whether this client should be retired.
func (c *Client) Invalid() bool { return c.invalid.Load() }

// IdentityChanged distinguishes a changed device from a failed transport.
func (c *Client) IdentityChanged() bool { return c.changed.Load() }

func (c *Client) identityChanged() error {
	c.changed.Store(true)
	c.invalid.Store(true)
	return &AuthError{Host: c.host}
}

// ProbeIdentity checks the original endpoint without sending a digest header.
func (c *Client) ProbeIdentity(ctx context.Context) (*DeviceInfo, error) {
	if c.Invalid() || c.name == "" || c.deviceID == "" {
		return nil, &AuthError{Host: c.host}
	}
	info, err := Probe(ctx, c.hc, c.host)
	if err != nil {
		c.invalid.Store(true)
		return nil, err
	}
	if info.ID != c.deviceID || identity.DeviceObjectName(info.MAC) != c.name {
		return nil, c.identityChanged()
	}
	if info.AuthEnabled {
		c.RequireAuth()
	} else if c.RequiresAuth() {
		// An off report can arrive here before the next sweep. A new
		// challenge may still be answered, but never reuse a signed session.
		c.mu.Lock()
		used := c.auth != nil && c.auth.nc > 0
		if used {
			c.auth = nil
		}
		c.mu.Unlock()
		if used {
			c.invalid.Store(true)
			return nil, &AuthError{Host: c.host}
		}
	}
	return info, nil
}

// Check every send, including a cached header and retries. Before writing
// settings that can carry credentials, verify a previously protected device
// with a fresh challenged read. First enrollment can start with auth off.
func (c *Client) beforeSend(ctx context.Context, secretWrite bool) error {
	if _, err := c.ProbeIdentity(ctx); err != nil {
		return err
	}
	if !secretWrite || !c.requireAuth.Load() {
		return nil
	}
	check := NewDeviceClient(c.host, c.name, c.deviceID, c.password, c.hc)
	check.retryDelay = c.retryDelay
	check.RequireAuth()
	config, err := check.GetConfig(ctx)
	if err != nil {
		if check.IdentityChanged() {
			return c.identityChanged()
		}
		c.invalid.Store(true)
		return err
	}
	if config == nil || check.auth == nil {
		c.invalid.Store(true)
		return &AuthError{Host: c.host}
	}
	c.mu.Lock()
	c.auth = check.auth
	c.mu.Unlock()
	_, err = c.ProbeIdentity(ctx)
	return err
}
