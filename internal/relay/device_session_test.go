package relay

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"net"
	"sync/atomic"
	"testing"
	"time"

	device "github.com/endless-net/relay/api/wire"
	trust "github.com/endless-net/relay/internal/wire"
)

func TestRotationPreservesSocketEpochAndRejectsStaleProof(t *testing.T) {
	issuer, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	identity, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := trust.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(issuer))
	if err != nil {
		t.Fatal(err)
	}
	var blocked atomic.Bool
	allowed := func(device.Credential) bool { return !blocked.Load() }
	srv := Server{DeviceIssuer: "https://control.example", PublicEndpoint: "edge.example:443", AccessAllowed: allowed, TrustBundleProvider: func() (trust.SigningTrustBundle, error) { return bundle, nil }}
	channel := bytes.Repeat([]byte{3}, 32)
	issue := func(expiry time.Time, sequence uint32) (device.Credential, device.DeviceProof) {
		t.Helper()
		token := device.Credential{DeviceClaims: device.DeviceClaims{Algorithm: device.CredentialAlgorithm, KeyID: bundle.ActiveKeyID, Issuer: srv.DeviceIssuer, Audience: device.RelayAudience, Scope: device.RelayConnectScope, WireGuardPublicKey: base64.StdEncoding.EncodeToString(channel), IdentityPublicKey: "enp_" + base64.RawURLEncoding.EncodeToString(identity), SessionID: "session", NetworkID: "network", NodeID: "node", AccessRevision: 1, ExpiresAt: expiry}}
		data, err := device.CredentialSigningPayload(token.DeviceClaims)
		if err != nil {
			t.Fatal(err)
		}
		token.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, data))
		data, err = device.DeviceProofPayload(token, srv.PublicEndpoint, channel, sequence)
		if err != nil {
			t.Fatal(err)
		}
		return token, device.DeviceProof{Sequence: sequence, Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, data))}
	}
	edge, client := net.Pipe()
	defer func() { _ = edge.Close() }()
	defer func() { _ = client.Close() }()
	expiry := time.Now().UTC().Add(time.Minute)
	first, oldProof := issue(expiry, 1)
	next, proof := issue(expiry.Add(time.Hour), 2)
	sess := &session{accessAllowed: allowed, conn: edge, writer: bufio.NewWriter(edge), sequence: 1, lastProof: oldProof, credential: first, lease: SessionLease{Epoch: 17}}
	update := &device.UpdateCredential{Credential: next, Proof: proof}
	decoder := device.NewDecoder(client)
	for range 2 {
		result := make(chan bool, 1)
		go func() { result <- srv.updateDeviceSession(sess, update, channel) }()
		if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		msg, err := decoder.Read()
		if err != nil {
			t.Fatal(err)
		}
		ack, ok := msg.(*device.CredentialUpdated)
		if !ok || ack.Sequence != 2 || !ack.ExpiresAt.Equal(next.ExpiresAt) || !<-result {
			t.Fatal("update acknowledgement mismatch")
		}
	}
	if sess.conn != edge || sess.lease.Epoch != 17 || sess.currentCredential() != next {
		t.Fatal("rotation changed ownership")
	}
	if srv.updateDeviceSession(sess, &device.UpdateCredential{Credential: first, Proof: oldProof}, channel) {
		t.Fatal("late proof accepted")
	}
	blocked.Store(true)
	if srv.updateDeviceSession(sess, update, channel) || sess.usable() {
		t.Fatal("revocation lost to retry")
	}
}
