package shelly

import "context"

const setAuthMethod = "Shelly.SetAuth"

// SetAuth enables (password non-empty) or disables (password empty) digest
// auth on the device. deviceID is the device's id, which doubles as the
// digest realm. A successful change retires the previous challenge.
func (c *Client) SetAuth(ctx context.Context, deviceID, password string) error {
	if c.name == "" || deviceID == "" || deviceID != c.deviceID {
		return &AuthError{Host: c.host}
	}
	params := map[string]any{"user": "admin", "realm": deviceID}
	if password == "" {
		params["ha1"] = nil
	} else {
		params["ha1"] = sha256hex("admin:" + deviceID + ":" + password)
	}
	if err := c.Call(ctx, setAuthMethod, params, nil); err != nil {
		return err
	}
	c.mu.Lock()
	c.auth = nil
	c.requireAuth.Store(password != "")
	c.mu.Unlock()
	return nil
}
