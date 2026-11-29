package relay

import "context"

// Reconcile serializes the registry snapshot with acquire + local insertion.
// A late release is harmless because it always carries the captured epoch.
func (s *Server) Reconcile(ctx context.Context, list func(context.Context) ([]SessionLease, error)) error {
	s.registrationMu.Lock()
	defer s.registrationMu.Unlock()
	registrations, err := list(ctx)
	if err != nil {
		return err
	}
	type key struct{ network, node string }
	active := make(map[key]int64, len(registrations))
	for _, lease := range registrations {
		active[key{lease.NetworkID, lease.NodeID}] = lease.Epoch
		if local := s.peerSession(lease.NetworkID, lease.NodeID); local != nil && local.lease.Epoch == lease.Epoch {
			continue
		}
		if err := s.Control.ReleaseSession(ctx, lease); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for network, peers := range s.sessions {
		for node, session := range peers {
			if active[key{network, node}] != session.lease.Epoch {
				session.revoke()
			}
		}
	}
	return nil
}
