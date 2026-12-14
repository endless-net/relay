//go:build product

package product

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	device "github.com/endless-net/relay/api/wire"

	"github.com/endless-net/relay/internal/testkit"
	wire "github.com/endless-net/relay/internal/wire"
)

func TestRuntimeAuthorityOutageAndLeaseRecovery(t *testing.T) {
	f := newFixture(t)
	a, _ := f.client(t, 0, 0)
	defer func() { _ = a.Close() }()
	b, destination := f.client(t, 1, 1)
	defer func() { _ = b.Close() }()
	c, source := f.client(t, 0, 2)
	defer func() { _ = c.Close() }()
	d, unusedDestination := f.client(t, 1, 3)
	defer func() { _ = d.Close() }()
	frame := wire.ClientFrame{Type: wire.MessageClientFrame, ProtocolVersion: 1, PeerNetworkID: "fixture", PeerID: "node-1", Payload: []byte("previously-authorized")}
	if err := json.NewEncoder(a).Encode(frame); err != nil {
		t.Fatal(err)
	}
	_ = b.SetReadDeadline(time.Now().Add(3 * time.Second))
	var prime wire.ServerFrame
	if err := destination.Decode(&prime); err != nil || string(prime.Payload) != "previously-authorized" {
		t.Fatal("failed to prime permitted pair", err)
	}
	failedAt := time.Now()
	f.authority.unavailable.Store(true)

	// node-2 -> node-3 is permitted by policy but has never had an allow grant.
	if err := json.NewEncoder(c).Encode(wire.ClientFrame{Type: wire.MessageClientFrame, ProtocolVersion: 1, PeerNetworkID: "fixture", PeerID: "node-3", Payload: []byte("new-pair-must-fail")}); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var denied wire.Error
	if err := source.Decode(&denied); err != nil || denied.Type != wire.MessageError {
		t.Fatal("new pair admitted during authority outage", err)
	}
	_ = d.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var unexpected wire.ServerFrame
	if err := unusedDestination.Decode(&unexpected); err == nil {
		t.Fatal("new pair delivered data during authority outage")
	}

	connection, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: 2 * time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: f.pki.roots, ServerName: "localhost"}}).DialContext(t.Context(), "tcp", f.public[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	credential, proof, err := testkit.Presentation(connection.(*tls.Conn), f.public[0], f.private, "fixture", "node-4", 1, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.SetDeadline(time.Now().Add(3 * time.Second))
	if err = json.NewEncoder(connection).Encode(device.ClientHello{Proof: proof, Type: device.MessageClientHello, ProtocolVersion: 1, Credential: credential}); err != nil {
		t.Fatal(err)
	}
	var rejected wire.Error
	if err = json.NewDecoder(connection).Decode(&rejected); err != nil || rejected.Type != wire.MessageError {
		t.Fatal("new session admitted during authority outage", err)
	}

	// Keep offering traffic on the previously granted pair until the session ends.
	stop, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop.Done():
				return
			case <-ticker.C:
				_ = a.SetWriteDeadline(failedAt.Add(15 * time.Second))
				if json.NewEncoder(a).Encode(frame) != nil {
					return
				}
			}
		}
	}()
	defer func() { cancel(); _ = a.Close(); <-done }()
	_ = b.SetReadDeadline(failedAt.Add(15 * time.Second))
	var lastPayload time.Duration
	for {
		var message struct {
			Type    string `json:"type"`
			Payload []byte `json:"payload"`
		}
		err = destination.Decode(&message)
		if err != nil {
			if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				t.Fatal("existing session outlived15s outage cutoff")
			}
			break
		}
		if message.Type == wire.MessageServerFrame {
			lastPayload = time.Since(failedAt)
			if lastPayload > 10500*time.Millisecond {
				t.Fatal("payload outlived10s offline grant", lastPayload)
			}
		}
	}
	cancel()
	_ = a.Close()
	<-done
	t.Logf("authority unavailable: new session/pair rejected; last payload=%s, session closed=%s", lastPayload, time.Since(failedAt))

	// Outlive the full instance lease. No process is restarted by the fixture.
	waitStatus(t, f.ctx, f.coordinatorDiagnostics, 503)
	for _, address := range f.diagnostics {
		waitStatus(t, f.ctx, address, 503)
	}
	if delay := time.Until(failedAt.Add(33 * time.Second)); delay > 0 {
		time.Sleep(delay)
	}
	for _, addr := range f.public {
		if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = conn.Close()
			t.Fatal("expired generation still listening")
		}
	}
	recoveredAt := time.Now()
	f.authority.unavailable.Store(false)
	waitReady(t, f.ctx, f.coordinatorDiagnostics)
	for _, address := range f.diagnostics {
		waitReady(t, f.ctx, address)
	}
	assertAlive(t, f.coordinator)
	for i, address := range f.diagnostics {
		assertAlive(t, f.processes[i])
		waitMeshPeer(t, address, recoveredAt.Add(15*time.Second))
	}
	freshA, _ := f.client(t, 0, 0)
	defer func() { _ = freshA.Close() }()
	freshB, freshReader := f.client(t, 1, 1)
	defer func() { _ = freshB.Close() }()
	if err = json.NewEncoder(freshA).Encode(frame); err != nil {
		t.Fatal(err)
	}
	_ = freshB.SetReadDeadline(recoveredAt.Add(15 * time.Second))
	var restored wire.ServerFrame
	if err = freshReader.Decode(&restored); err != nil || string(restored.Payload) != "previously-authorized" {
		t.Fatal("mesh did not recover after expiry", err)
	}
	if elapsed := time.Since(recoveredAt); elapsed > 15*time.Second {
		t.Fatal("recovery exceeded15s", elapsed)
	} else {
		t.Logf("without process restart, sessions+mesh recovered in %s", elapsed)
	}
}

// Local admission does not depend on every remote relay. Wait for the
// authenticated peer handshake, counting discovery against the same deadline.
func waitMeshPeer(t *testing.T, address string, deadline time.Time) {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(res.Body, 65536))
			_ = res.Body.Close()
			if readErr == nil && strings.Contains(string(body), "endlessnet_relay_mesh_ready_peers 1\n") {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("mesh handshake missed recovery deadline")
}

func TestRuntimeControlRestartAfterExpiry(t *testing.T) {
	f := newFixture(t)
	old := f.coordinator
	old.stop(t)
	for _, address := range f.diagnostics {
		waitStatus(t, f.ctx, address, 503)
	}
	// Wait until both control clients have definitively fenced their old boots.
	deadline := time.Now().Add(35 * time.Second)
	for _, process := range f.processes {
		for {
			raw, err := os.ReadFile(process.log)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "\"msg\":\"lease_expired\"") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("missing lease fence")
			}
			time.Sleep(100 * time.Millisecond)
		}
		assertAlive(t, process)
	}
	recovered := time.Now()
	f.coordinator = startChild(t, f.ctx, old.command.Path, nil, old.command.Env, f.dir)
	waitReady(t, f.ctx, f.coordinatorDiagnostics)
	for i, address := range f.diagnostics {
		waitReady(t, f.ctx, address)
		assertAlive(t, f.processes[i])
		waitMeshPeer(t, address, recovered.Add(15*time.Second))
	}
	t.Log("control restart recovery", time.Since(recovered))
}
