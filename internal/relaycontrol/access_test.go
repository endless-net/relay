package relaycontrol

import (
	"testing"

	upstream "github.com/endless-net/coordinator/api/relay/v1"
	device "github.com/endless-net/relay/api/wire"
)

func TestAccessSnapshotReplayAndScopedBlock(t *testing.T) {
	var p AccessProjection
	token := device.Credential{DeviceClaims: device.DeviceClaims{NetworkID: "net", NodeID: "a", SessionID: "session", AccessRevision: 5}}
	other := token
	other.SessionID = "other"
	begin := func(rev uint64) {
		t.Helper()
		if err := p.apply(&upstream.WatchAccessResponse{Revision: rev, Item: &upstream.WatchAccessResponse_Begin{Begin: &upstream.AccessSnapshotBegin{}}}); err != nil {
			t.Fatal(err)
		}
	}
	change := func(rev uint64, id string, deny bool, floor uint64) {
		t.Helper()
		if err := p.apply(&upstream.WatchAccessResponse{Revision: rev, Item: &upstream.WatchAccessResponse_Change{Change: &upstream.AccessChange{NetworkId: "net", NodeId: "a", SessionId: id, Blocked: deny, MinimumAccessRevision: floor}}}); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(rev uint64) {
		t.Helper()
		if err := p.apply(&upstream.WatchAccessResponse{Revision: rev, Item: &upstream.WatchAccessResponse_CaughtUp{CaughtUp: &upstream.AccessCaughtUp{}}}); err != nil {
			t.Fatal(err)
		}
	}
	begin(5)
	if p.Allowed(token) {
		t.Fatal("admission before snapshot completion")
	}
	commit(5)
	if !p.Allowed(token) {
		t.Fatal("synchronized scope unavailable")
	}
	change(6, "session", true, 6)
	if p.PermitsExisting(token) || p.SocketAllowed(token) || !p.Allowed(other) {
		t.Fatal("session revocation leaked across scopes")
	}
	if p.disconnected() != 6 || p.Allowed(other) || !p.PermitsExisting(other) {
		t.Fatal("disconnect lost scope or revision")
	}
	change(7, "session", false, 7)
	commit(7)
	if p.Allowed(token) {
		t.Fatal("old token revived after unblock")
	}
	token.AccessRevision = 7
	if !p.Allowed(token) {
		t.Fatal("new grant rejected")
	}
	begin(8)
	change(8, "", true, 8)
	if p.PermitsExisting(other) || !p.SocketAllowed(other) {
		t.Fatal("snapshot block did not deny frames while preserving the node socket")
	}
	commit(8)
	if p.Allowed(other) || !p.SocketAllowed(other) {
		t.Fatal("node block must reject a fresh admission and preserve the existing socket")
	}
	change(9, "other", true, 9)
	if p.SocketAllowed(other) {
		t.Fatal("node block masked an independent session revocation")
	}
	begin(10)
	if p.disconnected() != 0 {
		t.Fatal("resumed a partial snapshot")
	}
}

func TestAccessRevisionGapClosesAdmissionUntilFreshSnapshot(t *testing.T) {
	var p AccessProjection
	token := device.Credential{DeviceClaims: device.DeviceClaims{NetworkID: "net", NodeID: "node", SessionID: "sid", AccessRevision: 4}}
	begin := func(rev uint64) *upstream.WatchAccessResponse {
		return &upstream.WatchAccessResponse{Revision: rev, Item: &upstream.WatchAccessResponse_Begin{Begin: &upstream.AccessSnapshotBegin{}}}
	}
	caughtUp := func(rev uint64) *upstream.WatchAccessResponse {
		return &upstream.WatchAccessResponse{Revision: rev, Item: &upstream.WatchAccessResponse_CaughtUp{CaughtUp: &upstream.AccessCaughtUp{}}}
	}
	if err := p.apply(caughtUp(0)); err == nil || p.Ready() {
		t.Fatal("empty resume established trust")
	}
	if err := p.apply(begin(4)); err != nil {
		t.Fatal(err)
	}
	if err := p.apply(caughtUp(4)); err != nil || !p.Allowed(token) {
		t.Fatal("initial snapshot", err)
	}
	change := &upstream.AccessChange{NetworkId: "net", NodeId: "node", SessionId: "sid", MinimumAccessRevision: 6}
	if err := p.apply(&upstream.WatchAccessResponse{Revision: 6, Item: &upstream.WatchAccessResponse_Change{Change: change}}); err == nil || p.Allowed(token) || p.disconnected() != 4 {
		t.Fatal("non-contiguous update advanced admission")
	}
	if err := p.apply(begin(6)); err != nil {
		t.Fatal(err)
	}
	change.Blocked = true
	if err := p.apply(&upstream.WatchAccessResponse{Revision: 6, Item: &upstream.WatchAccessResponse_Change{Change: change}}); err != nil {
		t.Fatal(err)
	}
	if err := p.apply(caughtUp(6)); err != nil || !p.Ready() || p.PermitsExisting(token) {
		t.Fatal("recovered snapshot lost block", err)
	}
}
