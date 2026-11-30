package relaycontrol

import (
	"context"
	"errors"
	"sync"
	"time"

	relayapi "github.com/endless-net/relay/api/relay/v1"
	"google.golang.org/protobuf/proto"

	upstream "github.com/endless-net/coordinator/api/relay/v1"
	device "github.com/endless-net/relay/api/wire"
)

type accessScope struct{ network, node, session string }
type accessRule struct {
	blocked bool
	floor   uint64
}

// AccessProjection has one stream writer. Admission reads the last completed
// snapshot and applies newer denials immediately, even during replay.
type AccessProjection struct {
	mu               sync.RWMutex
	ready            bool
	cursor           uint64
	snapshotRevision uint64
	rules            map[accessScope]accessRule
	staging          map[accessScope]accessRule
}

func (p *AccessProjection) Allowed(token device.Credential) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ready && p.permits(token)
}

func (p *AccessProjection) PermitsExisting(token device.Credential) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.permits(token)
}

// SocketAllowed preserves session revocation and credential replacement. A
// node-wide block still denies admission and frames on this socket.
func (p *AccessProjection) SocketAllowed(token device.Credential) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	node := p.rules[accessScope{token.NetworkID, token.NodeID, ""}]
	session := p.rules[accessScope{token.NetworkID, token.NodeID, token.SessionID}]
	return (node.blocked || token.AccessRevision >= node.floor) &&
		!session.blocked && token.AccessRevision >= session.floor
}

func (p *AccessProjection) permits(token device.Credential) bool {
	for _, id := range []string{"", token.SessionID} {
		rule := p.rules[accessScope{token.NetworkID, token.NodeID, id}]
		if rule.blocked || token.AccessRevision < rule.floor {
			return false
		}
	}
	return true
}

func (p *AccessProjection) disconnected() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ready = false
	forceSnapshot := p.staging != nil
	p.staging = nil
	p.snapshotRevision = 0
	if forceSnapshot {
		return 0
	}
	return p.cursor
}

func (p *AccessProjection) apply(event *upstream.WatchAccessResponse) (err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Stop new admissions before releasing the projection lock on protocol failure.
	defer func() {
		if err != nil {
			p.ready = false
		}
	}()
	invalid := errors.New("invalid access revision")
	if event == nil || event.Revision == 0 || event.Revision < p.cursor {
		return invalid
	}
	if p.rules == nil {
		p.rules = make(map[accessScope]accessRule)
	}
	switch item := event.Item.(type) {
	case *upstream.WatchAccessResponse_Begin:
		if item.Begin == nil || p.staging != nil {
			return invalid
		}
		p.ready = false
		p.snapshotRevision = event.Revision
		p.staging = make(map[accessScope]accessRule)
	case *upstream.WatchAccessResponse_Change:
		c := item.Change
		if c == nil || c.MinimumAccessRevision == 0 || c.MinimumAccessRevision > event.Revision || !canonicalRequired(c.NetworkId) || !canonicalRequired(c.NodeId) || (c.SessionId != "" && !canonicalRequired(c.SessionId)) {
			return invalid
		}
		key := accessScope{c.NetworkId, c.NodeId, c.SessionId}
		rule := accessRule{c.Blocked, c.MinimumAccessRevision}
		if p.staging != nil {
			if event.Revision != p.snapshotRevision {
				return invalid
			}
			if _, dup := p.staging[key]; dup {
				return invalid
			}
			p.staging[key] = rule
			// Never relax existing restrictions until the snapshot is complete.
			old := p.rules[key]
			p.rules[key] = accessRule{old.blocked || rule.blocked, max(old.floor, rule.floor)}
		} else {
			if p.cursor == 0 || event.Revision != p.cursor+1 || rule.floor < p.rules[key].floor {
				return invalid
			}
			p.rules[key] = rule
			p.cursor = event.Revision
		}
	case *upstream.WatchAccessResponse_CaughtUp:
		if item.CaughtUp == nil {
			return invalid
		}
		if p.staging != nil {
			if event.Revision != p.snapshotRevision {
				return invalid
			}
			p.rules, p.staging = p.staging, nil
		} else if event.Revision != p.cursor {
			return invalid
		}
		p.cursor = event.Revision
		p.ready = true
	default:
		return invalid
	}
	return nil
}

func (c *Client) RunAccess(ctx context.Context, projection *AccessProjection, enforce func()) error {
	var after uint64
	for ctx.Err() == nil {
		streamCtx, cancel := context.WithCancel(ctx)
		stream, err := c.Control.WatchAccessChanges(streamCtx, &relayapi.WatchAccessChangesRequest{RelayId: c.RelayID, BootId: c.BootID, AfterRevision: after})
		invalid := false
		for err == nil {
			row, recvErr := stream.Recv()
			if recvErr != nil {
				break
			}
			var event upstream.WatchAccessResponse
			if rejectResponse(row) != nil || proto.Unmarshal(row.CoordinatorEvent, &event) != nil || rejectResponse(&event) != nil || projection.apply(&event) != nil {
				invalid = true
				break
			}
			change := event.GetChange()
			if event.GetCaughtUp() != nil || (change != nil && (change.SessionId != "" || !change.Blocked)) {
				enforce()
			}
		}
		cancel()
		after = projection.disconnected()
		if invalid {
			after = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.heartbeatInterval()):
		}
	}
	return ctx.Err()
}

func (p *AccessProjection) Ready() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ready
}
