package relay

import (
	"context"
	"errors"
	"time"

	device "github.com/endless-net/relay/api/wire"
)

type SessionLease struct {
	NetworkID string
	NodeID    string
	RelayID   string
	BootID    string
	Epoch     int64
}

type PeerRoute struct {
	ValidUntil      time.Time
	CurrentDeadline func() time.Time
	Valid           func() bool
	RelayID         string
	BootID          string
	Epoch           int64
}

type ControlPlane interface {
	AuthorizationDeadline(device.Credential) time.Time
	AcquireSession(context.Context, device.Credential) (SessionLease, error)
	ReleaseSession(context.Context, SessionLease) error
	AuthorizePeer(context.Context, device.Credential, int64, string, string) (PeerRoute, error)
}

// AuthorizationDeadline cannot extend a route's originally captured lifetime.
func (r PeerRoute) AuthorizationDeadline() time.Time {
	until := r.ValidUntil
	if r.CurrentDeadline != nil {
		current := r.CurrentDeadline()
		if current.IsZero() {
			return time.Time{}
		}
		if until.IsZero() || current.Before(until) {
			until = current
		}
	}
	return until
}

type MeshForwarder interface {
	Forward(context.Context, PeerRoute, string, string, string, string, []byte) error
}

var (
	ErrControlUnavailable = errors.New("relay control plane is unavailable")
	ErrDestinationFenced  = errors.New("relay mesh destination is fenced")
)
