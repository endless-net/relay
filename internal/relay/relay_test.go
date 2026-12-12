//go:build integration

package relay

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/endless-net/relay/internal/testkit"

	device "github.com/endless-net/relay/api/wire"

	protocolv1 "github.com/endless-net/relay/internal/wire"
)

type testControl struct {
	blocked       atomic.Bool
	mu            sync.Mutex
	nextEpoch     int64
	sessions      map[string]SessionLease
	acquireHook   func(context.Context, device.Credential) (SessionLease, error)
	authorizeHook func(context.Context, device.Credential, int64, string, string) (PeerRoute, error)
}

func (c *testControl) AuthorizationDeadline(credential device.Credential) time.Time {
	return time.Now().Add(time.Minute)
}

func (c *testControl) AcquireSession(ctx context.Context, credential device.Credential) (SessionLease, error) {
	if c.acquireHook != nil {
		return c.acquireHook(ctx, credential)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextEpoch++
	lease := SessionLease{NetworkID: credential.NetworkID, NodeID: credential.NodeID, RelayID: "relay-test", BootID: "boot-test", Epoch: c.nextEpoch}
	if c.sessions == nil {
		c.sessions = make(map[string]SessionLease)
	}
	c.sessions[credential.NetworkID+"/"+credential.NodeID] = lease
	return lease, nil
}

func (c *testControl) ReleaseSession(context.Context, SessionLease) error { return nil }

func (c *testControl) AuthorizePeer(ctx context.Context, credential device.Credential, sourceEpoch int64, peerNetworkID, peerID string) (PeerRoute, error) {
	if c.authorizeHook != nil {
		return c.authorizeHook(ctx, credential, sourceEpoch, peerNetworkID, peerID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lease, ok := c.sessions[peerNetworkID+"/"+peerID]
	if !ok {
		return PeerRoute{}, errors.New("peer is unavailable")
	}
	return PeerRoute{ValidUntil: time.Now().Add(10 * time.Second), RelayID: lease.RelayID, BootID: lease.BootID, Epoch: lease.Epoch}, nil
}

type testMesh struct{}

func (*testMesh) Forward(context.Context, PeerRoute, string, string, string, string, []byte) error {
	return nil
}

func TestNewServerRequiresProductionDependencies(t *testing.T) {
	certificate, _ := tlsCertificateForTest(t)
	valid := ServerConfig{DeviceIssuer: "https://control.test", PublicEndpoint: "edge.test:443", AccessAllowed: func(device.Credential) bool { return true }, AccessExisting: func(device.Credential) bool { return true },
		Addr:                "127.0.0.1:1",
		TLSConfig:           &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13},
		RelayID:             "relay-test",
		Control:             &testControl{},
		Mesh:                &testMesh{},
		TrustBundleProvider: func() (protocolv1.SigningTrustBundle, error) { return protocolv1.SigningTrustBundle{}, nil },
	}
	for _, test := range []struct {
		name   string
		mutate func(*ServerConfig)
	}{
		{name: "TLS", mutate: func(config *ServerConfig) { config.TLSConfig = nil }},
		{name: "TLS 1.2", mutate: func(config *ServerConfig) { config.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12} }},
		{name: "control", mutate: func(config *ServerConfig) { config.Control = nil }},
		{name: "mesh", mutate: func(config *ServerConfig) { config.Mesh = nil }},
		{name: "trust provider", mutate: func(config *ServerConfig) { config.TrustBundleProvider = nil }},
		{name: "negative timeout", mutate: func(config *ServerConfig) { config.AuthTimeout = -time.Second }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := valid
			test.mutate(&config)
			if _, err := NewServer(config); err == nil {
				t.Fatal("invalid production configuration was accepted")
			}
		})
	}
	if _, err := NewServer(valid); err != nil {
		t.Fatalf("valid production configuration: %v", err)
	}
}

func TestDecodeRelayLineRejectsUnknownFieldsAndTrailingJSON(t *testing.T) {
	for _, line := range [][]byte{
		[]byte(`{"type":"client_frame","protocol_version":1,"peer_id":"node","payload":"YQ==","legacy":true}`),
		[]byte(`{"type":"client_frame","protocol_version":1,"peer_id":"node","payload":"YQ=="} {}`),
	} {
		var frame protocolv1.ClientFrame
		if err := protocolv1.DecodeStrict(line, &frame); err == nil {
			t.Fatalf("invalid relay line was accepted: %s", line)
		}
	}
}

func TestRelayRequiresExplicitVersionAndForwardsOverTLS13(t *testing.T) {
	server, roots, privateKey, control, cancel, done := startRelayForTest(t, 500*time.Millisecond)
	defer stopRelayForTest(t, cancel, done)

	unversioned := dialTLSForTest(t, server.Addr, roots)
	credential, _ := signedForSocket(t, unversioned, privateKey, "network", "legacy", 1, time.Now().Add(time.Hour))
	if err := json.NewEncoder(unversioned).Encode(device.ClientHello{Credential: credential}); err != nil {
		t.Fatal(err)
	}
	var protocolError protocolv1.Error
	if err := json.NewDecoder(unversioned).Decode(&protocolError); err != nil {
		t.Fatal(err)
	}
	_ = unversioned.Close()
	if protocolError.Type != protocolv1.MessageError || protocolError.ProtocolVersion != protocolv1.Version {
		t.Fatalf("protocol error = %#v", protocolError)
	}

	peerB, readerB := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node-b", 0)
	defer func() { _ = peerB.Close() }()
	peerA, _ := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node-a", 0)
	defer func() { _ = peerA.Close() }()
	payload := []byte("opaque relay payload")
	if err := json.NewEncoder(peerA).Encode(protocolv1.ClientFrame{Type: protocolv1.MessageClientFrame, ProtocolVersion: protocolv1.Version, PeerNetworkID: "network", PeerID: "node-b", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	var frame protocolv1.ServerFrame
	if err := json.NewDecoder(readerB).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.Type != protocolv1.MessageServerFrame || frame.ProtocolVersion != protocolv1.Version || frame.FromNodeID != "node-a" || string(frame.Payload) != string(payload) {
		t.Fatalf("forwarded frame = %#v", frame)
	}
	control.mu.Lock()
	epoch := control.sessions["network/node-b"].Epoch
	control.mu.Unlock()
	if err := server.DeliverRemote("network", "node-a", "network", "node-b", epoch+1, time.Now().Add(time.Second), nil, payload); !errors.Is(err, ErrDestinationFenced) {
		t.Fatalf("fenced delivery error = %v", err)
	}
}

func TestRelayEmitsRequestedHeartbeat(t *testing.T) {
	server, roots, privateKey, _, cancel, done := startRelayForTest(t, time.Second)
	defer stopRelayForTest(t, cancel, done)
	connection, reader := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node", protocolv1.MinHeartbeatIntervalMS)
	defer func() { _ = connection.Close() }()
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var heartbeat protocolv1.Heartbeat
	if err := json.NewDecoder(reader).Decode(&heartbeat); err != nil {
		t.Fatal(err)
	}
	if heartbeat.Type != protocolv1.MessageHeartbeat || heartbeat.ProtocolVersion != protocolv1.Version || heartbeat.Time == "" {
		t.Fatalf("heartbeat = %#v", heartbeat)
	}
}

func TestRelayAcquireSessionUsesAuthTimeout(t *testing.T) {
	server, roots, privateKey, control, cancel, done := startRelayForTest(t, 50*time.Millisecond)
	defer stopRelayForTest(t, cancel, done)
	control.acquireHook = func(ctx context.Context, _ device.Credential) (SessionLease, error) {
		<-ctx.Done()
		return SessionLease{}, ctx.Err()
	}
	connection := dialTLSForTest(t, server.Addr, roots)
	defer func() { _ = connection.Close() }()
	credential, proof := signedForSocket(t, connection, privateKey, "network", "node", 1, time.Now().Add(time.Hour))
	started := time.Now()
	if err := json.NewEncoder(connection).Encode(device.ClientHello{Proof: proof, Type: device.MessageClientHello, ProtocolVersion: protocolv1.Version, Credential: credential}); err != nil {
		t.Fatal(err)
	}
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var response protocolv1.Error
	if err := json.NewDecoder(connection).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("AcquireSession took %s", elapsed)
	}
}

func TestSessionAccessEventClosesSession(t *testing.T) {
	srv, roots, key, control, cancel, done := startRelayForTest(t, time.Second)
	defer stopRelayForTest(t, cancel, done)
	conn, _ := authenticateRelayForTest(t, srv.Addr, roots, key, "network", "node", 0)
	defer conn.Close()
	control.blocked.Store(true)
	srv.EnforceSessionAccess(srv.AccessExisting)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || isNetTimeout(err) {
		t.Fatalf("revoked socket remained open: %v", err)
	}
}

func TestNodeBlockPreservesActiveSocket(t *testing.T) {
	srv, roots, key, control, cancel, done := startRelayForTest(t, time.Second)
	defer stopRelayForTest(t, cancel, done)
	conn, reader := authenticateRelayForTest(t, srv.Addr, roots, key, "network", "node", 0)
	defer conn.Close()
	control.blocked.Store(true)
	srv.EnforceSessionAccess(func(device.Credential) bool { return true })
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		frame := protocolv1.ClientFrame{Type: protocolv1.MessageClientFrame, ProtocolVersion: protocolv1.Version, PeerNetworkID: "network", PeerID: "peer", Payload: []byte{1}}
		if err := json.NewEncoder(conn).Encode(frame); err != nil {
			t.Fatal(err)
		}
		var response protocolv1.Error
		if err := json.NewDecoder(reader).Decode(&response); err != nil || response.Error != "pair_denied" {
			t.Fatalf("frame on blocked socket: %v, %v", response, err)
		}
	}
}

func TestControlUnavailableDuringPeerAuthorizationRejectsTransmission(t *testing.T) {
	server, roots, privateKey, control, cancel, done := startRelayForTest(t, 50*time.Millisecond)
	defer stopRelayForTest(t, cancel, done)
	peerB, readerB := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node-b", 0)
	defer func() { _ = peerB.Close() }()
	peerA, readerA := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node-a", 0)
	defer func() { _ = peerA.Close() }()

	control.authorizeHook = func(context.Context, device.Credential, int64, string, string) (PeerRoute, error) {
		return PeerRoute{}, fmt.Errorf("%w: test outage", ErrControlUnavailable)
	}
	if err := json.NewEncoder(peerA).Encode(protocolv1.ClientFrame{Type: protocolv1.MessageClientFrame, ProtocolVersion: protocolv1.Version, PeerNetworkID: "network", PeerID: "node-b", Payload: []byte("fail-closed")}); err != nil {
		t.Fatal(err)
	}
	if err := peerA.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	decoderA := json.NewDecoder(readerA)
	var relayError protocolv1.Error
	if err := decoderA.Decode(&relayError); err != nil {
		t.Fatal(err)
	}
	if relayError.Type != protocolv1.MessageError || relayError.Error == "" {
		t.Fatalf("relay error = %#v", relayError)
	}
	// The valid Node session may remain open; unavailable pair authority rejects
	// this transmission rather than revoking that independent Node grant.
	_ = peerB.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	var delivered json.RawMessage
	if err := json.NewDecoder(readerB).Decode(&delivered); err == nil {
		t.Fatal("unconfirmed pair delivered payload")
	} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatal("valid destination session unexpectedly closed", err)
	}
}

func TestPeerDenialDoesNotCloseSession(t *testing.T) {
	server, roots, privateKey, control, cancel, done := startRelayForTest(t, 500*time.Millisecond)
	defer stopRelayForTest(t, cancel, done)
	peerB, readerB := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node-b", 0)
	defer func() { _ = peerB.Close() }()
	peerA, readerA := authenticateRelayForTest(t, server.Addr, roots, privateKey, "network", "node-a", 0)
	defer func() { _ = peerA.Close() }()

	control.mu.Lock()
	allowed := control.sessions["network/node-b"]
	control.mu.Unlock()
	var denied atomic.Bool
	denied.Store(true)
	control.authorizeHook = func(context.Context, device.Credential, int64, string, string) (PeerRoute, error) {
		if denied.Load() {
			return PeerRoute{}, errors.New("peer denied")
		}
		return PeerRoute{RelayID: allowed.RelayID, BootID: allowed.BootID, Epoch: allowed.Epoch}, nil
	}
	if err := json.NewEncoder(peerA).Encode(protocolv1.ClientFrame{Type: protocolv1.MessageClientFrame, ProtocolVersion: protocolv1.Version, PeerNetworkID: "network", PeerID: "node-b", Payload: []byte("denied")}); err != nil {
		t.Fatal(err)
	}
	var relayError protocolv1.Error
	if err := json.NewDecoder(readerA).Decode(&relayError); err != nil {
		t.Fatal(err)
	}
	denied.Store(false)
	payload := []byte("allowed-after-denial")
	if err := json.NewEncoder(peerA).Encode(protocolv1.ClientFrame{Type: protocolv1.MessageClientFrame, ProtocolVersion: protocolv1.Version, PeerNetworkID: "network", PeerID: "node-b", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	var frame protocolv1.ServerFrame
	if err := json.NewDecoder(readerB).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.FromNodeID != "node-a" || string(frame.Payload) != string(payload) {
		t.Fatalf("forwarded frame = %#v", frame)
	}
}

func startRelayForTest(t *testing.T, authTimeout time.Duration) (*Server, *x509.CertPool, *mldsa.PrivateKey, *testControl, context.CancelFunc, <-chan error) {
	t.Helper()
	privateKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	publicKey := privateKey.PublicKey().Bytes()
	bundle, err := protocolv1.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(publicKey))
	if err != nil {
		t.Fatal(err)
	}
	certificate, roots := tlsCertificateForTest(t)
	control := &testControl{}
	server, err := NewServer(ServerConfig{DeviceIssuer: "https://control.test", PublicEndpoint: "edge.test:443", AccessAllowed: func(device.Credential) bool { return true }, AccessExisting: func(device.Credential) bool { return !control.blocked.Load() },
		Addr:        freeTCPAddr(t),
		TLSConfig:   &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13},
		RelayID:     "relay-test",
		Control:     control,
		Mesh:        &testMesh{},
		AuthTimeout: authTimeout,
		TrustBundleProvider: func() (protocolv1.SigningTrustBundle, error) {
			return bundle, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe(ctx) }()
	return server, roots, privateKey, control, cancel, done
}

func stopRelayForTest(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("relay shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay shutdown timed out")
	}
}

func authenticateRelayForTest(t *testing.T, addr string, roots *x509.CertPool, privateKey *mldsa.PrivateKey, networkID, nodeID string, heartbeatMS int) (net.Conn, *bufio.Reader) {
	t.Helper()
	connection := dialTLSForTest(t, addr, roots)
	token, proof := signedForSocket(t, connection, privateKey, networkID, nodeID, 1, time.Now().Add(time.Hour))
	hello := device.ClientHello{Type: device.MessageClientHello, ProtocolVersion: device.Version, Credential: token, Proof: proof, HeartbeatIntervalMS: heartbeatMS}
	if err := json.NewEncoder(connection).Encode(hello); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	var ready protocolv1.Ready
	if err := json.NewDecoder(reader).Decode(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Type != protocolv1.MessageReady || ready.ProtocolVersion != protocolv1.Version || !ready.Ready {
		t.Fatalf("relay ready = %#v", ready)
	}
	return connection, reader
}

func signedForSocket(t *testing.T, conn net.Conn, issuer *mldsa.PrivateKey, network, node string, seq uint32, expires time.Time) (device.Credential, device.DeviceProof) {
	t.Helper()
	token, proof, err := testkit.Presentation(conn.(*tls.Conn), "edge.test:443", issuer, network, node, seq, expires)
	if err != nil {
		t.Fatal(err)
	}
	return token, proof
}
func dialTLSForTest(t *testing.T, addr string, roots *x509.CertPool) net.Conn {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		dialer := &net.Dialer{Timeout: 200 * time.Millisecond}
		connection, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{RootCAs: roots, ServerName: "localhost", MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13})
		if err == nil {
			if connection.ConnectionState().Version != tls.VersionTLS13 {
				t.Fatalf("relay TLS version = %#x", connection.ConnectionState().Version)
			}
			return connection
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("dial relay %s: %v", addr, lastErr)
	return nil
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func tlsCertificateForTest(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	certificate := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: privateKey, Leaf: parsed}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return certificate, roots
}
func TestFourPeersAcrossDeviceTokenExpiry(t *testing.T) {
	server, roots, key, control, cancel, done := startRelayForTest(t, time.Second)
	defer stopRelayForTest(t, cancel, done)
	conn := dialTLSForTest(t, server.Addr, roots)
	defer conn.Close()
	originalExpiry := time.Now().Add(800 * time.Millisecond)
	first, proof := signedForSocket(t, conn, key, "network", "source", 1, originalExpiry)
	send := func(msg any) {
		t.Helper()
		if err := json.NewEncoder(conn).Encode(msg); err != nil {
			t.Fatal(err)
		}
	}
	send(device.ClientHello{Type: device.MessageClientHello, ProtocolVersion: device.Version, Credential: first, Proof: proof})
	decoder := device.NewDecoder(conn)
	if err := conn.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if msg, err := decoder.Read(); err != nil || msg.(*device.Ready).Ready != true {
		t.Fatal("source not ready", err)
	}
	var readers []*bufio.Reader
	peers := []string{"a", "b", "c", "d"}
	for _, id := range peers {
		peer, reader := authenticateRelayForTest(t, server.Addr, roots, key, "network", id, 0)
		defer peer.Close()
		if err := peer.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
			t.Fatal(err)
		}
		readers = append(readers, reader)
	}
	round := func(payload string) {
		t.Helper()
		for i, id := range peers {
			send(device.ClientFrame{Type: device.MessageClientFrame, ProtocolVersion: device.Version, PeerID: id, PeerNetworkID: "network", Payload: []byte(payload)})
			var frame device.ServerFrame
			if err := json.NewDecoder(readers[i]).Decode(&frame); err != nil || string(frame.Payload) != payload {
				t.Fatal(id, err)
			}
		}
	}
	round("before")
	control.mu.Lock()
	epoch := control.nextEpoch
	control.mu.Unlock()
	time.Sleep(time.Until(originalExpiry) + 10*time.Millisecond)
	round("after")
	control.mu.Lock()
	after := control.nextEpoch
	control.mu.Unlock()
	if after != epoch {
		t.Fatal("rotation acquired another epoch")
	}
	// Bind the original credential to a new TLS exporter, so expiry alone
	// accounts for the rejected handshake.
	stale := dialTLSForTest(t, server.Addr, roots)
	defer stale.Close()
	if err := stale.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	token, replayProof := signedForSocket(t, stale, key, "network", "source", 1, originalExpiry)
	if token != first {
		t.Fatal("expected original credential")
	}
	if err := json.NewEncoder(stale).Encode(device.ClientHello{Type: device.MessageClientHello, ProtocolVersion: device.Version, Credential: token, Proof: replayProof}); err != nil {
		t.Fatal(err)
	}
	var denied device.Error
	if err := json.NewDecoder(stale).Decode(&denied); err != nil || denied.Error != "invalid_credential" {
		t.Fatal("expired handshake", err, denied.Error)
	}
	fresh, _ := authenticateRelayForTest(t, server.Addr, roots, key, "network", "source", 0)
	defer fresh.Close()

}
