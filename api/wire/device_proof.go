package wire

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Export 32 bytes from the established TLS connection with this label and nil context.
const DeviceProofExporterLabel = "EXPORTER-EndlessNet-Relay-Device-Proof-v1"

type DeviceProof struct {
	Sequence  uint32 `json:"sequence"`
	Signature string `json:"signature"`
}

func (p DeviceProof) valid() bool {
	return p.Sequence != 0 && encodedSize(base64.RawURLEncoding, p.Signature, ed25519.SignatureSize)
}

// Relay and Client use their own authenticated endpoint and TLS exporter. The
// recipient must enforce the next sequence on this socket before applying an update.
// An exact retry of the last accepted token and proof returns its cached ACK.
func DeviceProofPayload(token Credential, endpoint string, exporter []byte, sequence uint32) ([]byte, error) {
	if !validCredential(token) || !canonicalID(endpoint) || !utf8.ValidString(endpoint) || len(endpoint) > MaxLineBytes/6 || len(exporter) != 32 || sequence == 0 {
		return nil, ErrMessage
	}
	token.ExpiresAt = token.ExpiresAt.UTC()
	signed, err := json.Marshal(token)
	if err != nil {
		return nil, ErrMessage
	}
	digest := sha256.Sum256(signed)
	return json.Marshal(struct {
		Purpose  string `json:"purpose"`
		Endpoint string `json:"endpoint"`
		Token    []byte `json:"token_sha256"`
		Channel  []byte `json:"channel"`
		Sequence uint32 `json:"sequence"`
	}{"endlessnet-relay-device-proof-v1", endpoint, digest[:], exporter, sequence})
}

// VerifyDeviceProof checks key possession after the issuer signature, trust
// domain and authorization window of token have been validated by Relay.
func VerifyDeviceProof(token Credential, endpoint string, exporter []byte, expectedSequence uint32, proof DeviceProof) bool {
	if proof.Sequence != expectedSequence || !proof.valid() {
		return false
	}
	payload, err := DeviceProofPayload(token, endpoint, exporter, expectedSequence)
	if err != nil {
		return false
	}
	key, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token.IdentityPublicKey, "enp_"))
	sig, _ := base64.RawURLEncoding.DecodeString(proof.Signature)
	return ed25519.Verify(ed25519.PublicKey(key), payload, sig)
}
