// Package testkit supplies synthetic device presentations for isolated tests.
package testkit

import (
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"time"

	device "github.com/endless-net/relay/api/wire"
	protocolv1 "github.com/endless-net/relay/internal/wire"
)

func Presentation(conn *tls.Conn, endpoint string, issuer *mldsa.PrivateKey, network, node string, seq uint32, expires time.Time) (device.Credential, device.DeviceProof, error) {
	seed := sha256.Sum256([]byte("synthetic fixture device:" + network + "/" + node))
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed[:])
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	if issuer == nil || issuer.PublicKey().Parameters() != mldsa.MLDSA65() {
		return device.Credential{}, device.DeviceProof{}, errors.New("invalid fixture issuer")
	}
	keyID, err := protocolv1.SigningKeyID(base64.RawURLEncoding.EncodeToString(issuer.PublicKey().Bytes()))
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	token := device.Credential{DeviceClaims: device.DeviceClaims{Algorithm: device.CredentialAlgorithm, KeyID: keyID, Issuer: "https://control.test", Audience: device.RelayAudience, Scope: device.RelayConnectScope, WireGuardPublicKey: base64.StdEncoding.EncodeToString(seed[:]), IdentityPublicKey: "enp_" + base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()), SessionID: node, NetworkID: network, NodeID: node, AccessRevision: 1, ExpiresAt: expires.UTC()}}
	data, err := device.CredentialSigningPayload(token.DeviceClaims)
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	signature, err := issuer.Sign(nil, data, nil)
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	token.Signature = base64.RawURLEncoding.EncodeToString(signature)
	state := conn.ConnectionState()
	channel, err := state.ExportKeyingMaterial(device.DeviceProofExporterLabel, nil, 32)
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	data, err = device.DeviceProofPayload(token, endpoint, channel, seq)
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	signature, err = private.Sign(nil, data, nil)
	if err != nil {
		return device.Credential{}, device.DeviceProof{}, err
	}
	return token, device.DeviceProof{Sequence: seq, Signature: base64.RawURLEncoding.EncodeToString(signature)}, nil
}
