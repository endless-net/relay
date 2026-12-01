package relay

import (
	"encoding/base64"
	"time"

	device "github.com/endless-net/relay/api/wire"
)

func (s *Server) validPresentation(token device.Credential, proof device.DeviceProof, channel []byte, sequence uint32) bool {
	if s.AccessAllowed == nil || !s.AccessAllowed(token) {
		return false
	}
	bundle, err := s.relaySigningTrustBundle()
	if err != nil {
		return false
	}
	now := time.Now()
	trusted, err := bundle.Resolve(token.KeyID, now)
	if err != nil {
		return false
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(trusted.PublicKey)
	return err == nil && device.VerifyCredential(token, s.DeviceIssuer, key, now) && device.VerifyDeviceProof(token, s.PublicEndpoint, channel, sequence, proof)
}

func (s *session) startExpiry() {
	go func() {
		timer := time.NewTimer(time.Until(s.authorizationDeadline()))
		defer timer.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-timer.C:
			}
			remaining := time.Until(s.authorizationDeadline())
			if remaining <= 0 {
				s.close()
				return
			}
			timer.Reset(remaining)
		}
	}()
}
