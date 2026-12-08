package relay

import (
	"bytes"
	"crypto/mldsa"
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
		key, err := mldsa.GenerateKey(mldsa.MLDSA65())
		if err != nil {
			t.Fatal(err)
		}
		priv, err := mldsa.GenerateKey(mldsa.MLDSA65())
		if err != nil {
			t.Fatal(err)
		}
		bundle, err := trust.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		var blocked atomic.Bool
		allowed := func(device.Credential) bool { return !blocked.Load() }
		srv := Server{DeviceIssuer: "https://control.example", PublicEndpoint: "edge.example:443", AccessAllowed: allowed, TrustBundleProvider: func() (trust.SigningTrustBundle, error) { return bundle, nil }}
		channel := bytes.Repeat([]byte{3}, 32)
		issue := func(expiry time.Time, sequence uint32) (device.Credential, device.DeviceProof) {
			t.Helper()
			token := device.Credential{DeviceClaims: device.DeviceClaims{Algorithm: device.CredentialAlgorithm, KeyID: bundle.ActiveKeyID, Issuer: srv.DeviceIssuer, Audience: device.RelayAudience, Scope: device.RelayConnectScope, WireGuardPublicKey: base64.StdEncoding.EncodeToString(channel), IdentityPublicKey: "enp_" + base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()), SessionID: "session", NetworkID: "network", NodeID: "node", AccessRevision: 1, ExpiresAt: expiry}}
			data, err := device.CredentialSigningPayload(token.DeviceClaims)
			if err != nil {
				t.Fatal(err)
			}
			signature, err := key.Sign(nil, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			token.Signature = base64.RawURLEncoding.EncodeToString(signature)
			data, err = device.DeviceProofPayload(token, srv.PublicEndpoint, channel, sequence)
			if err != nil {
				t.Fatal(err)
			}
			signature, err = priv.Sign(nil, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			return token, device.DeviceProof{Sequence: sequence, Signature: base64.RawURLEncoding.EncodeToString(signature)}
		}
		expiry := time.Now().UTC().Add(time.Hour)
		first, proof := issue(expiry, 1)
		if !srv.validPresentation(first, proof, channel, 1) {
			t.Fatal("initial handshake rejected")
		}

		for _, name := range []string{"credential signature", "proof signature", "legacy algorithm", "legacy bundle", "revoked key", "wrong channel", "wrong sequence", "nonempty context"} {
			func() {
				token, candidate := first, proof
				current := bundle
				current.Keys = append([]trust.SigningTrustKey(nil), bundle.Keys...)
				candidateChannel, candidateSequence := channel, uint32(1)
				switch name {
				case "credential signature":
					token.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, device.SignatureSize))
				case "proof signature":
					candidate.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, device.SignatureSize))
				case "legacy algorithm":
					token.Algorithm = "ed25519-relay-device-v4"
				case "legacy bundle":
					current.Version = 1
					current.Keys[0].Algorithm = "ed25519"
				case "revoked key":
					current.Keys = nil
				case "wrong channel":
					candidateChannel = bytes.Repeat([]byte{4}, 32)
				case "wrong sequence":
					candidateSequence = 2
				case "nonempty context":
					payload, err := device.DeviceProofPayload(token, srv.PublicEndpoint, channel, 1)
					if err != nil {
						t.Fatal(err)
					}
					signature, err := priv.Sign(nil, payload, &mldsa.Options{Context: "other-purpose"})
					if err != nil {
						t.Fatal(err)
					}
					candidate.Signature = base64.RawURLEncoding.EncodeToString(signature)
				}
				srv.TrustBundleProvider = func() (trust.SigningTrustBundle, error) { return current, nil }
				if srv.validPresentation(token, candidate, candidateChannel, candidateSequence) {
					t.Fatalf("%s: invalid presentation accepted", name)
				}
			}()
		}
		srv.TrustBundleProvider = func() (trust.SigningTrustBundle, error) { return bundle, nil }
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
