package relay

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	device "github.com/endless-net/relay/api/wire"
	trust "github.com/endless-net/relay/internal/wire"
)

func TestTokenExpiryAppliesOnlyToHandshake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
		expiry := time.Now().UTC().Add(time.Hour)
		first, proof := issue(expiry, 1)
		if !srv.validPresentation(first, proof, channel, 1) {
			t.Fatal("initial handshake rejected")
		}
		sess := session{credential: first, accessAllowed: allowed}
		time.Sleep(time.Hour)
		if !sess.usable() || srv.validPresentation(first, proof, channel, 1) {
			t.Fatal("credential expiry must fence only new handshakes")
		}
		next, freshProof := issue(time.Now().UTC().Add(time.Hour), 1)
		if !srv.validPresentation(next, freshProof, channel, 1) {
			t.Fatal("fresh handshake rejected")
		}
		blocked.Store(true)
		if sess.usable() {
			t.Fatal("blocked session remained usable")
		}
	})
}
