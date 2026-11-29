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

func (s *session) currentCredential() device.Credential {
	s.tokenMu.RLock()
	defer s.tokenMu.RUnlock()
	return s.credential
}

// The socket reader serializes updates. Writers take a detached token snapshot.
func (s *Server) updateDeviceSession(sess *session, update *device.UpdateCredential, channel []byte) bool {
	old := sess.currentCredential()
	next := update.Credential
	if !sess.usable() || !s.validPresentation(next, update.Proof, channel, update.Proof.Sequence) {
		return false
	}
	if update.Proof.Sequence == sess.sequence {
		if next != old || update.Proof != sess.lastProof {
			return false
		}
	} else {
		if update.Proof.Sequence != sess.sequence+1 || next.NetworkID != old.NetworkID || next.NodeID != old.NodeID ||
			next.SessionID != old.SessionID || next.WireGuardPublicKey != old.WireGuardPublicKey || next.IdentityPublicKey != old.IdentityPublicKey ||
			next.AccessRevision < old.AccessRevision || !next.ExpiresAt.After(old.ExpiresAt) {
			return false
		}
		sess.tokenMu.Lock()
		if !time.Now().Before(old.ExpiresAt) || !s.AccessAllowed(next) || sess.closed.Load() {
			sess.tokenMu.Unlock()
			return false
		}
		sess.credential = next
		select {
		case sess.tokenChanged <- struct{}{}:
		default:
		}
		sess.tokenMu.Unlock()
		sess.sequence = update.Proof.Sequence
		sess.lastProof = update.Proof
	}
	raw, err := device.MarshalMessage(&device.CredentialUpdated{Type: device.MessageCredentialUpdated, ProtocolVersion: device.Version, Sequence: sess.sequence, ExpiresAt: next.ExpiresAt})
	if err != nil {
		return false
	}
	sess.writeMu.Lock()
	defer sess.writeMu.Unlock()
	if err = sess.conn.SetWriteDeadline(time.Now().Add(outboundWriteTimeout)); err != nil {
		return false
	}
	defer func() { _ = sess.conn.SetWriteDeadline(time.Time{}) }()
	if _, err = sess.writer.Write(raw); err != nil {
		return false
	}
	return sess.writer.Flush() == nil
}

// A timer for a replaced token may fire after rotation. Serialize expiry with
// the update commit and recheck the currently accepted token before closing.
func (s *session) startExpiry() {
	go func() {
		timer := time.NewTimer(time.Until(s.authorizationDeadline()))
		defer timer.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-timer.C:
			case <-s.tokenChanged:
			}
			s.tokenMu.Lock()
			remaining := time.Until(s.credentialDeadline(s.credential))
			if remaining <= 0 {
				s.close()
				s.tokenMu.Unlock()
				return
			}
			s.tokenMu.Unlock()
			timer.Reset(remaining)
		}
	}()
}
