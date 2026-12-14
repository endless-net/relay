package mesh

import (
	"context"
	"testing"

	relayapi "github.com/endless-net/relay/api/relay/v1"
)

func TestRetryPreservesInboundOnlyForUnchangedOwner(t *testing.T) {
	m := NewManager(t.Context(), "local", "boot", nil, nil)
	defer m.Close()
	remote := &relayapi.RelayInstance{RelayId: "remote", BootId: "old", MeshAddr: "remote:9444"}
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	p := &peerConnection{ctx: ctx, cancel: cancel, instance: remote, send: make(chan meshItem, 1)}
	p.closed.Store(true)
	p.incoming.Store(true)
	m.peers[remote.RelayId] = p
	m.UpdatePeers([]*relayapi.RelayInstance{remote})
	if ctx.Err() != nil || m.peers[remote.RelayId] != p || !p.incoming.Load() {
		t.Fatal("retry cancelled authenticated inbound stream")
	}
	m.UpdatePeers([]*relayapi.RelayInstance{{RelayId: "remote", BootId: "new", MeshAddr: "remote:9444"}})
	if ctx.Err() == nil || m.peers[remote.RelayId] == p {
		t.Fatal("old boot not fenced")
	}
	m.Close()
	m.UpdatePeers([]*relayapi.RelayInstance{remote})
	if len(m.peers) != 0 {
		t.Fatal("peer resurrected after shutdown")
	}
}
