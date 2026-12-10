package navidrome

import (
	"errors"
	"fmt"
	"net/url"
)

// Ping checks that Navidrome answers and accepts the login. rejected is true
// when the login was refused, now or within the last authPause (it then
// does not call again, so a health check cannot add to Navidrome's lockout).
// Errors never carry the request URL, whose token is derived from the
// password.
func (c *Client) Ping() (rejected bool, err error) {
	if !c.Enabled() {
		return false, fmt.Errorf("navidrome is not configured")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused() {
		return true, nil
	}
	if _, err := c.call("ping", nil); err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return false, fmt.Errorf("ping request failed: %w", ue.Err)
		}
		return c.paused(), err
	}
	return false, nil
}
