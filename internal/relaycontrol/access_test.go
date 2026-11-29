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
	if p.PermitsExisting(token) || !p.Allowed(other) {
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
	if p.PermitsExisting(other) || p.disconnected() != 0 {
		t.Fatal("incomplete snapshot lost revocation or resumed partial snapshot")
	}
}
