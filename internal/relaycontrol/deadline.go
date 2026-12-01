package relaycontrol

import (
	"time"

	device "github.com/endless-net/relay/api/wire"
)

// AuthorizationDeadline captures current trust freshness and the instance lease without starting a new freshness window.
func (c *Client) AuthorizationDeadline(_ device.Credential) time.Time {
	c.mu.RLock()
	trustAt, until := c.trustAt, c.leaseExpires
	c.mu.RUnlock()
	if trustAt.IsZero() || until.IsZero() {
		return time.Time{}
	}
	if limit := trustAt.Add(10 * time.Second); limit.Before(until) {
		until = limit
	}
	if !time.Now().Before(until) {
		return time.Time{}
	}
	return until
}
