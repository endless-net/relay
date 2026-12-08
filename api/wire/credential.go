package wire

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

const RelayAudience = "relay"
const RelayConnectScope = "relay:connect"

// The credential version selects pure ML-DSA-65 over canonical JSON, with empty
// context. Key IDs bind the algorithm and SHA-256 of the raw public key.
const (
	PublicKeySize = mldsa.MLDSA65PublicKeySize
	SignatureSize = mldsa.MLDSA65SignatureSize
	KeyIDPrefix   = "ml-dsa-65:"
)

func encodedSize(encoding *base64.Encoding, value string, size int) bool {
	if len(value) != encoding.EncodedLen(size) {
		return false
	}
	data, err := encoding.Strict().DecodeString(value)
	return err == nil && len(data) == size && encoding.EncodeToString(data) == value
}

func (c DeviceClaims) valid() bool {
	key, ok := strings.CutPrefix(c.KeyID, KeyIDPrefix)
	identity, hasPrefix := strings.CutPrefix(c.IdentityPublicKey, "enp_")
	return ok && hasPrefix && c.Algorithm == CredentialAlgorithm &&
		c.Audience == RelayAudience && c.Scope == RelayConnectScope &&
		utf8.ValidString(c.Issuer) && utf8.ValidString(c.NetworkID) && utf8.ValidString(c.NodeID) &&
		canonicalID(c.SessionID) && utf8.ValidString(c.SessionID) && c.AccessRevision != 0 && canonicalID(c.Issuer) && canonicalID(c.NetworkID) && canonicalID(c.NodeID) &&
		len(c.Issuer)+len(c.NetworkID)+len(c.NodeID)+len(c.SessionID) <= MaxLineBytes/6 &&
		encodedSize(base64.RawURLEncoding, key, 32) && encodedSize(base64.RawURLEncoding, identity, PublicKeySize) &&
		encodedSize(base64.StdEncoding, c.WireGuardPublicKey, 32) &&
		!c.ExpiresAt.IsZero() && c.ExpiresAt.Year() >= 0 && c.ExpiresAt.Year() <= 9999
}

// CredentialSigningPayload is shared by the issuer and Relay verifier. Issuance
// and verification each bind the issuer to the configured trust domain.
func CredentialSigningPayload(claims DeviceClaims) ([]byte, error) {
	if !claims.valid() {
		return nil, ErrMessage
	}
	claims.ExpiresAt = claims.ExpiresAt.UTC()
	raw, err := json.Marshal(claims)
	if err != nil || len(raw) > MaxLineBytes {
		return nil, ErrMessage
	}
	return raw, nil
}

// VerifyCredential uses the currently trusted public key for this purpose and
// issuer. Key revocation and key validity windows are owned by the trust bundle.
func VerifyCredential(token Credential, issuer string, publicKey []byte, now time.Time) bool {
	if len(publicKey) != PublicKeySize || now.IsZero() || !now.Before(token.ExpiresAt) || token.Issuer != issuer || !validCredential(token) {
		return false
	}
	digest := sha256.Sum256(publicKey)
	if token.KeyID != KeyIDPrefix+base64.RawURLEncoding.EncodeToString(digest[:]) {
		return false
	}
	payload, err := CredentialSigningPayload(token.DeviceClaims)
	if err != nil {
		return false
	}
	signature, _ := base64.RawURLEncoding.DecodeString(token.Signature)
	return verifySignature(publicKey, payload, signature)
}

func verifySignature(public, message, signature []byte) bool {
	if len(public) != PublicKeySize || len(signature) != SignatureSize {
		return false
	}
	key, err := mldsa.NewPublicKey(mldsa.MLDSA65(), public)
	return err == nil && mldsa.Verify(key, message, signature, nil) == nil
}
