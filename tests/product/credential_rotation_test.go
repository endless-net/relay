//go:build product

package product

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	device "github.com/endless-net/relay/api/wire"
	"github.com/endless-net/relay/internal/testkit"
	"github.com/jackc/pgx/v5"
)

func TestFourRelayPathsSurviveOriginalCredentialExpiry(t *testing.T) {
	f := newFixture(t)
	f.authority.fourPeers.Store(true)
	var peers [4]*json.Decoder
	var replies [4]*json.Encoder
	for i := range peers {
		conn, reader := f.client(t, i%2, i+1)
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
		peers[i] = reader
		replies[i] = json.NewEncoder(conn)
	}
	oldExpiry := time.Now().Add(5 * time.Second).UTC()
	source, reader := f.clientUntil(t, 0, 0, oldExpiry)
	defer func() { _ = source.Close() }()
	_ = source.SetDeadline(time.Now().Add(20 * time.Second))
	writer := json.NewEncoder(source)
	_, port, err := net.SplitHostPort(f.registryAddress)
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(t.Context(), fmt.Sprintf("host=%s port=%s dbname=relay009 user=relaytest sslmode=disable", filepath.Join(f.dir, "pgsocket"), port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(t.Context()) }()
	type placement struct {
		relay, boot string
		epoch       int64
	}
	current := func() placement {
		t.Helper()
		var p placement
		if err := db.QueryRow(t.Context(), "SELECT relay_id,boot_id,epoch FROM node_session_leases WHERE network_id=$1 AND node_id=$2", "fixture", "node-0").Scan(&p.relay, &p.boot, &p.epoch); err != nil {
			t.Fatal(err)
		}
		return p
	}
	deliver := func(round int) {
		t.Helper()
		for i, peer := range peers {
			payload := []byte(fmt.Sprintf("round-%d/peer-%d", round, i+1))
			if err := writer.Encode(device.ClientFrame{Type: device.MessageClientFrame, ProtocolVersion: device.Version, PeerNetworkID: "fixture", PeerID: fmt.Sprintf("node-%d", i+1), Payload: payload}); err != nil {
				t.Fatal(err)
			}
			var frame device.ServerFrame
			if err := peer.Decode(&frame); err != nil || frame.Type != device.MessageServerFrame || frame.FromNetworkID != "fixture" || frame.FromNodeID != "node-0" || !bytes.Equal(frame.Payload, payload) {
				t.Fatalf("round %d peer %d: frame delivery failed (%v)", round, i+1, err)
			}
			if err := replies[i].Encode(device.ClientFrame{Type: device.MessageClientFrame, ProtocolVersion: device.Version, PeerNetworkID: "fixture", PeerID: "node-0", Payload: payload}); err != nil {
				t.Fatal(err)
			}
			var echo device.ServerFrame
			if err := reader.Decode(&echo); err != nil || echo.Type != device.MessageServerFrame || echo.FromNetworkID != "fixture" || echo.FromNodeID != fmt.Sprintf("node-%d", i+1) || !bytes.Equal(echo.Payload, payload) {
				t.Fatalf("round %d peer %d: reverse delivery failed (%v)", round, i+1, err)
			}

		}
	}
	original := current()
	deliver(1)
	newExpiry := oldExpiry.Add(time.Minute)
	token, proof, err := testkit.Presentation(source.(*tls.Conn), f.public[0], f.private, "fixture", "node-0", 2, newExpiry)
	if err != nil {
		t.Fatal(err)
	}
	update := device.UpdateCredential{Type: device.MessageUpdateCredential, ProtocolVersion: device.Version, Credential: token, Proof: proof}
	// Simulate loss of the first acknowledgement at the caller. Resend the same
	// signed request on this socket and consume both replies before frame I/O.
	for range 2 {
		if err := writer.Encode(update); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		var ack device.CredentialUpdated
		if err := reader.Decode(&ack); err != nil || ack.Type != device.MessageCredentialUpdated || ack.Sequence != 2 || !ack.ExpiresAt.Equal(newExpiry) {
			t.Fatalf("invalid rotation acknowledgement (%v)", err)
		}
	}
	time.Sleep(time.Until(oldExpiry.Add(100 * time.Millisecond)))
	deliver(2)
	if after := current(); original != after || after.epoch < 1 {
		t.Fatalf("registry placement changed: %v -> %v", original, after)
	}
	t.Logf("four paths delivered before and after original expiry on the same connections; source registry epoch=%d", original.epoch)
}
