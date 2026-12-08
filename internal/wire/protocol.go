package wire

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	device "github.com/endless-net/relay/api/wire"
)

const (
	Version                   = 1
	MaxFramePayloadBytes      = 64 * 1024
	MinHeartbeatIntervalMS    = 100
	MaxHeartbeatIntervalMS    = 30_000
	SigningTrustBundleVersion = 2
	SigningKeyMLDSA65         = "ml-dsa-65"
)

const (
	MessageReady       = "ready"
	MessageClientFrame = "client_frame"
	MessageServerFrame = "server_frame"
	MessageError       = "error"
	MessageHeartbeat   = "heartbeat"
)

func DecodeStrict(raw []byte, target any) error {
	if err := CheckJSON(raw); err != nil {
		return err
	}
	if err := exactFields(raw, reflect.TypeOf(target)); err != nil {
		return err
	}
	return decodeCheckedJSON(raw, target)
}

func SigningKeyID(publicKey string) (string, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimSpace(publicKey))
	if err != nil || len(raw) != device.PublicKeySize || base64.RawURLEncoding.EncodeToString(raw) != strings.TrimSpace(publicKey) {
		return "", errors.New("invalid ML-DSA-65 relay signing public key")
	}
	sum := sha256.Sum256(raw)
	return device.KeyIDPrefix + base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

type SigningTrustKey struct {
	KeyID     string     `json:"key_id"`
	Algorithm string     `json:"algorithm"`
	PublicKey string     `json:"public_key"`
	NotBefore *time.Time `json:"not_before,omitempty"`
	NotAfter  *time.Time `json:"not_after,omitempty"`
}

type SigningTrustBundle struct {
	Version     int               `json:"version"`
	ActiveKeyID string            `json:"active_key_id"`
	Keys        []SigningTrustKey `json:"keys"`
}

func NewSigningTrustBundle(publicKey string) (SigningTrustBundle, error) {
	keyID, err := SigningKeyID(publicKey)
	if err != nil {
		return SigningTrustBundle{}, err
	}
	return SigningTrustBundle{Version: SigningTrustBundleVersion, ActiveKeyID: keyID, Keys: []SigningTrustKey{{KeyID: keyID, Algorithm: SigningKeyMLDSA65, PublicKey: strings.TrimSpace(publicKey)}}}, nil
}

func (b SigningTrustBundle) Validate() error {
	if b.Version != SigningTrustBundleVersion || !isCanonicalRequired(b.ActiveKeyID) || len(b.Keys) == 0 {
		return errors.New("invalid relay signing trust bundle")
	}
	seen := make(map[string]struct{}, len(b.Keys))
	activeFound := false
	for _, key := range b.Keys {
		if !isCanonicalRequired(key.KeyID) || key.Algorithm != SigningKeyMLDSA65 {
			return errors.New("invalid relay signing trust key")
		}
		if _, exists := seen[key.KeyID]; exists {
			return fmt.Errorf("relay signing trust key %s is duplicated", key.KeyID)
		}
		seen[key.KeyID] = struct{}{}
		derived, err := SigningKeyID(key.PublicKey)
		if err != nil || derived != key.KeyID {
			return fmt.Errorf("relay signing trust key %s does not match its public key", key.KeyID)
		}
		if key.NotBefore != nil && key.NotAfter != nil && !key.NotAfter.After(*key.NotBefore) {
			return fmt.Errorf("relay signing trust key %s has an invalid validity window", key.KeyID)
		}
		activeFound = activeFound || key.KeyID == b.ActiveKeyID
	}
	if !activeFound {
		return errors.New("relay signing trust bundle active key is missing")
	}
	return nil
}

func (b SigningTrustBundle) Resolve(keyID string, at time.Time) (SigningTrustKey, error) {
	if err := b.Validate(); err != nil {
		return SigningTrustKey{}, err
	}
	for _, key := range b.Keys {
		if key.KeyID != keyID {
			continue
		}
		if key.NotBefore != nil && at.UTC().Before(key.NotBefore.UTC()) {
			return SigningTrustKey{}, errors.New("relay signing key is not yet trusted")
		}
		if key.NotAfter != nil && !at.UTC().Before(key.NotAfter.UTC()) {
			return SigningTrustKey{}, errors.New("relay signing key trust has expired")
		}
		return key, nil
	}
	return SigningTrustKey{}, fmt.Errorf("relay signing key id %s is not trusted", keyID)
}

type ClientFrame struct {
	Type            string `json:"type"`
	ProtocolVersion int    `json:"protocol_version"`
	PeerID          string `json:"peer_id"`
	PeerNetworkID   string `json:"peer_network_id"`
	Payload         []byte `json:"payload"`
}

func (m ClientFrame) Validate() error {
	if m.Type != MessageClientFrame || m.ProtocolVersion != Version {
		return errors.New("unsupported relay protocol")
	}
	if !isCanonicalRequired(m.PeerNetworkID) {
		return errors.New("relay peer_network_id is required")
	}
	if !isCanonicalRequired(m.PeerID) {
		return errors.New("relay peer_id is required")
	}
	if len(m.Payload) == 0 {
		return errors.New("relay payload is required")
	}
	if len(m.Payload) > MaxFramePayloadBytes {
		return fmt.Errorf("relay payload exceeds %d bytes", MaxFramePayloadBytes)
	}
	return nil
}

type ServerFrame struct {
	CurrentDeadline func() time.Time `json:"-"`
	ValidUntil      time.Time        `json:"-"`
	Guard           func() bool      `json:"-"`
	ReservedBytes   int64            `json:"-"`
	Type            string           `json:"type"`
	ProtocolVersion int              `json:"protocol_version"`
	FromNodeID      string           `json:"from_node_id"`
	FromNetworkID   string           `json:"from_network_id"`
	Payload         []byte           `json:"payload"`
}

type Ready struct {
	Type            string `json:"type"`
	ProtocolVersion int    `json:"protocol_version"`
	Ready           bool   `json:"ready"`
}

type Error struct {
	Type            string `json:"type"`
	ProtocolVersion int    `json:"protocol_version"`
	Error           string `json:"error"`
}

type Heartbeat struct {
	Type            string `json:"type"`
	ProtocolVersion int    `json:"protocol_version"`
	Time            string `json:"time"`
}

func isCanonicalRequired(value string) bool {
	return value != "" && value == strings.TrimSpace(value)
}
