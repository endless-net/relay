// Package wire содержит JSON DTO публичного Relay wire v1.
// Эти типы не проверяют подпись, authority или срок права.
package wire

import "time"

type Endpoint struct {
	ID       string `json:"id"`
	Addr     string `json:"addr"`
	Protocol string `json:"protocol"`
	Region   string `json:"region,omitempty"`
	Priority int    `json:"priority"`
}

type EndpointSnapshot struct {
	Version   int64      `json:"version"`
	Endpoints []Endpoint `json:"endpoints"`
}

type DeviceClaims struct {
	Algorithm          string    `json:"algorithm"`
	KeyID              string    `json:"key_id"`
	Issuer             string    `json:"issuer"`
	Audience           string    `json:"audience"`
	Scope              string    `json:"scope"`
	WireGuardPublicKey string    `json:"wireguard_public_key"`
	IdentityPublicKey  string    `json:"identity_public_key"`
	NetworkID          string    `json:"network_id"`
	NodeID             string    `json:"node_id"`
	SessionID          string    `json:"session_id"`
	AccessRevision     uint64    `json:"access_revision,string"`
	ExpiresAt          time.Time `json:"expires_at"`
}

type Credential struct {
	DeviceClaims
	Signature string `json:"signature"`
}
