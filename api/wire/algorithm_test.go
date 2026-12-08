package wire_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"

	"github.com/endless-net/relay/api/wire"
)

func TestCredentialRejectsOtherAlgorithmsSizesAndContext(t *testing.T) {
	raw, err := os.ReadFile("../fixtures/Credential.valid.json")
	if err != nil {
		t.Fatal(err)
	}
	var token wire.Credential
	if err := json.Unmarshal(raw, &token); err != nil {
		t.Fatal(err)
	}
	public, private, _ := generateKey(t)
	digest := sha256.Sum256(public.Bytes())
	token.KeyID = wire.KeyIDPrefix + base64.RawURLEncoding.EncodeToString(digest[:])
	message, err := wire.CredentialSigningPayload(token.DeviceClaims)
	if err != nil {
		t.Fatal(err)
	}
	signature := sign(t, private, message)
	token.Signature = base64.RawURLEncoding.EncodeToString(signature)
	now := token.ExpiresAt.Add(-1)
	if !wire.VerifyCredential(token, token.Issuer, public.Bytes(), now) {
		t.Fatal("valid signature rejected")
	}
	contextSignature, err := private.SignDeterministic(message, &mldsa.Options{Context: "other protocol"})
	if err != nil {
		t.Fatal(err)
	}
	classical := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	tampered := bytes.Clone(signature)
	tampered[0] ^= 1
	for name, signature := range map[string][]byte{
		"context":   contextSignature,
		"ed25519":   ed25519.Sign(classical, message),
		"truncated": signature[:len(signature)-1],
		"extended":  append(bytes.Clone(signature), 0),
		"tampered":  tampered,
	} {
		t.Run(name, func(t *testing.T) {
			changed := token
			changed.Signature = base64.RawURLEncoding.EncodeToString(signature)
			if wire.VerifyCredential(changed, token.Issuer, public.Bytes(), now) {
				t.Fatal("invalid signature accepted")
			}
		})
	}
	for _, public := range [][]byte{nil, classical.Public().(ed25519.PublicKey), public.Bytes()[:wire.PublicKeySize-1]} {
		if wire.VerifyCredential(token, token.Issuer, public, now) {
			t.Fatal("invalid public key accepted")
		}
	}
}

func TestMLDSAHelloFitsBoundAndProofRejectsContext(t *testing.T) {
	raw, err := os.ReadFile("../fixtures/ClientHello.valid.json")
	if err != nil {
		t.Fatal(err)
	}
	var hello wire.ClientHello
	if err := json.Unmarshal(raw, &hello); err != nil {
		t.Fatal(err)
	}
	public, private, _ := generateKey(t)
	hello.Credential.IdentityPublicKey = "enp_" + base64.RawURLEncoding.EncodeToString(public.Bytes())
	channel := bytes.Repeat([]byte{1}, 32)
	const endpoint = "edge.example:443"
	message, err := wire.DeviceProofPayload(hello.Credential, endpoint, channel, 1)
	if err != nil {
		t.Fatal(err)
	}
	hello.Proof.Signature = base64.RawURLEncoding.EncodeToString(sign(t, private, message))
	if !wire.VerifyDeviceProof(hello.Credential, endpoint, channel, 1, hello.Proof) {
		t.Fatal("valid proof rejected")
	}
	line, err := wire.MarshalMessage(&hello)
	if err != nil || len(line) > wire.MaxLineBytes {
		t.Fatal("ML-DSA hello exceeds framing bound", err)
	}
	if _, err := wire.NewDecoder(bytes.NewReader(line)).Read(); err != nil {
		t.Fatal(err)
	}
	contextSignature, err := private.SignDeterministic(message, &mldsa.Options{Context: "other protocol"})
	if err != nil {
		t.Fatal(err)
	}
	hello.Proof.Signature = base64.RawURLEncoding.EncodeToString(contextSignature)
	if wire.VerifyDeviceProof(hello.Credential, endpoint, channel, 1, hello.Proof) {
		t.Fatal("proof with foreign context accepted")
	}
}
