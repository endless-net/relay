package relaycoordinator

import (
	"context"
	"errors"
	"strings"
	"time"

	relayapi "github.com/endless-net/relay/api/relay/v1"
	"github.com/endless-net/relay/internal/authz"
	relayv1 "github.com/endless-net/relay/internal/grpcwire"
	"github.com/endless-net/relay/internal/store"
	"github.com/endless-net/relay/internal/tlsconfig"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type Server struct {
	ForwardAccess func(context.Context, uint64, func([]byte) error) error
	relayapi.UnimplementedRelayControlServer

	IdentityPolicy tlsconfig.IdentityPolicy
	Store          store.Store
	Authorizer     authz.Authorizer
	InstanceTTL    time.Duration
}

func (s *Server) RegisterInstance(ctx context.Context, request *relayapi.RegisterInstanceRequest) (*relayapi.RegisterInstanceResponse, error) {
	if err := s.authorizeRelayIdentity(ctx, request.GetRelayId()); err != nil {
		return nil, err
	}
	if !canonicalRequired(request.GetBootId()) || !canonicalRequired(request.GetMeshAddr()) {
		return nil, status.Error(codes.InvalidArgument, "boot_id and mesh_addr are required")
	}
	peers, expires, err := s.Store.RegisterInstance(ctx, store.Instance{RelayID: request.GetRelayId(), BootID: request.GetBootId(), MeshAddr: request.GetMeshAddr()}, s.instanceTTL())
	if err != nil {
		return nil, mapStoreError(err)
	}
	bundle, err := s.relayTrustBundle(ctx)
	if err != nil {
		return nil, err
	}
	return &relayapi.RegisterInstanceResponse{Peers: protoInstances(peers), LeaseExpiresUnixNano: expires.UnixNano(), RelayTrustBundle: bundle}, nil
}

func (s *Server) HeartbeatInstance(ctx context.Context, request *relayapi.HeartbeatInstanceRequest) (*relayapi.HeartbeatInstanceResponse, error) {
	if err := s.authorizeRelayIdentity(ctx, request.GetRelayId()); err != nil {
		return nil, err
	}
	if !canonicalRequired(request.GetBootId()) {
		return nil, status.Error(codes.InvalidArgument, "boot_id is required")
	}
	peers, expires, err := s.Store.HeartbeatInstance(ctx, request.GetRelayId(), request.GetBootId(), s.instanceTTL())
	if err != nil {
		return nil, mapStoreError(err)
	}
	bundle, err := s.relayTrustBundle(ctx)
	if err != nil {
		return nil, err
	}
	return &relayapi.HeartbeatInstanceResponse{Peers: protoInstances(peers), LeaseExpiresUnixNano: expires.UnixNano(), RelayTrustBundle: bundle}, nil
}

func (s *Server) relayTrustBundle(ctx context.Context) (*relayapi.SigningTrustBundle, error) {
	bundle, err := s.Authorizer.RelayTrustBundle(ctx)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "relay trust bundle unavailable")
	}
	if err := bundle.Validate(); err != nil {
		return nil, status.Error(codes.Unavailable, "relay trust bundle unavailable")
	}
	return relayv1.TrustBundleFromProtocol(bundle), nil
}

func (s *Server) AcquireSession(ctx context.Context, request *relayapi.AcquireSessionRequest) (*relayapi.AcquireSessionResponse, error) {
	if err := s.authorizeRelayIdentity(ctx, request.GetRelayId()); err != nil {
		return nil, err
	}
	if !canonicalRequired(request.GetBootId()) {
		return nil, status.Error(codes.InvalidArgument, "boot_id is required")
	}
	if !canonicalRequired(request.NetworkId) || !canonicalRequired(request.NodeId) {
		return nil, status.Error(codes.InvalidArgument, "network and node are required")
	}
	lease, err := s.Store.AcquireSession(ctx, store.Session{NetworkID: request.NetworkId, NodeID: request.NodeId, RelayID: request.RelayId, BootID: request.BootId})
	if err != nil {
		return nil, mapStoreError(err)
	}
	return &relayapi.AcquireSessionResponse{Epoch: lease.Epoch}, nil
}

func (s *Server) ReconcileSessions(request *relayapi.ReconcileSessionsRequest, stream relayapi.RelayControl_ReconcileSessionsServer) error {
	ctx := stream.Context()
	if err := s.authorizeRelayIdentity(ctx, request.GetRelayId()); err != nil {
		return err
	}
	if !canonicalRequired(request.GetBootId()) {
		return status.Error(codes.InvalidArgument, "boot_id required")
	}
	sessions, err := s.Store.BootSessions(ctx, request.RelayId, request.BootId)
	if err != nil {
		return mapStoreError(err)
	}
	for _, s := range sessions {
		if err := stream.Send(&relayapi.SessionRegistration{NetworkId: s.NetworkID, NodeId: s.NodeID, Epoch: s.Epoch}); err != nil {
			return err
		}
	}
	return nil
}
func (s *Server) ReleaseSession(ctx context.Context, request *relayapi.ReleaseSessionRequest) (*relayapi.ReleaseSessionResponse, error) {
	if err := s.authorizeRelayIdentity(ctx, request.GetRelayId()); err != nil {
		return nil, err
	}
	lease, err := sessionFromRequest(request)
	if err != nil {
		return nil, err
	}
	err = s.Store.ReleaseSession(ctx, lease)
	if err != nil {
		return nil, mapStoreError(err)
	}
	return &relayapi.ReleaseSessionResponse{}, nil
}

func (s *Server) AuthorizePeer(ctx context.Context, request *relayapi.AuthorizePeerRequest) (*relayapi.AuthorizePeerResponse, error) {
	if err := s.authorizeRelayIdentity(ctx, request.GetRelayId()); err != nil {
		return nil, err
	}
	if !canonicalRequired(request.GetBootId()) || !canonicalRequired(request.GetPeerId()) || !canonicalRequired(request.GetPeerNetworkId()) || request.GetSourceEpoch() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "source session and peer identity are required")
	}
	if !canonicalRequired(request.NetworkId) || !canonicalRequired(request.NodeId) {
		return nil, status.Error(codes.InvalidArgument, "source identity required")
	}
	source, err := s.Store.ResolveSession(ctx, request.NetworkId, request.NodeId, time.Now().UTC())
	if err != nil || source.RelayID != request.GetRelayId() || source.BootID != request.GetBootId() || source.Epoch != request.GetSourceEpoch() {
		return nil, status.Error(codes.FailedPrecondition, "source relay session is fenced")
	}
	if err := s.Authorizer.AuthorizePeer(ctx, source.NetworkID, source.NodeID, request.GetPeerNetworkId(), request.GetPeerId()); err != nil {
		return nil, mapAuthorizationError(err)
	}
	destination, err := s.Store.ResolveSession(ctx, request.GetPeerNetworkId(), request.GetPeerId(), time.Now().UTC())
	if err != nil {
		return nil, status.Error(codes.NotFound, "relay peer is not connected")
	}
	return &relayapi.AuthorizePeerResponse{DestinationRelayId: destination.RelayID, DestinationBootId: destination.BootID, DestinationEpoch: destination.Epoch}, nil
}

func (s *Server) authorizeRelayIdentity(ctx context.Context, requestedRelayID string) error {
	if s.Store == nil || s.Authorizer == nil {
		return status.Error(codes.FailedPrecondition, "relay coordinator is not configured")
	}
	if !canonicalRequired(requestedRelayID) {
		return status.Error(codes.InvalidArgument, "relay_id is required")
	}
	relayID, err := relayIDFromPeerWithPolicy(ctx, s.IdentityPolicy)
	if err != nil {
		return status.Error(codes.Unauthenticated, err.Error())
	}
	if relayID != requestedRelayID {
		return status.Error(codes.PermissionDenied, "relay certificate identity does not match relay_id")
	}
	return nil
}

func relayIDFromPeerWithPolicy(ctx context.Context, policy tlsconfig.IdentityPolicy) (string, error) {
	peerInfo, ok := peer.FromContext(ctx)
	if !ok || peerInfo.AuthInfo == nil {
		return "", errors.New("verified relay certificate is required")
	}
	tlsInfo, ok := peerInfo.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return "", errors.New("verified relay certificate is required")
	}
	peerID, err := tlsconfig.PeerID(tlsInfo.State)
	if err != nil {
		return "", errors.New("verified relay certificate is required")
	}
	prefix := "spiffe://" + policy.Effective().TrustDomain + "/service/relay/"
	raw := peerID.String()
	if !strings.HasPrefix(raw, prefix) || !canonicalRequired(strings.TrimPrefix(raw, prefix)) {
		return "", errors.New("relay certificate URI SAN is invalid")
	}
	relayID := strings.TrimPrefix(raw, prefix)
	expected, err := policy.RelayIdentity(relayID)
	if err != nil || peerID != expected {
		return "", errors.New("relay certificate URI SAN is invalid")
	}
	return relayID, nil
}

func protoInstances(instances []store.Instance) []*relayapi.RelayInstance {
	result := make([]*relayapi.RelayInstance, 0, len(instances))
	for _, instance := range instances {
		result = append(result, &relayapi.RelayInstance{RelayId: instance.RelayID, BootId: instance.BootID, MeshAddr: instance.MeshAddr})
	}
	return result
}

func mapStoreError(err error) error {
	switch {
	case errors.Is(err, store.ErrFenced), errors.Is(err, store.ErrSessionFenced):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, store.ErrSessionMissing):
		return status.Error(codes.NotFound, err.Error())
	default:
		return status.Error(codes.Unavailable, "relay coordinator store unavailable")
	}
}

func mapAuthorizationError(err error) error {
	if errors.Is(err, authz.ErrDenied) {
		return status.Error(codes.PermissionDenied, "relay authorization denied")
	}
	return status.Error(codes.Unavailable, "relay authorization unavailable")
}

func (s *Server) instanceTTL() time.Duration {
	if s.InstanceTTL > 0 {
		return s.InstanceTTL
	}
	return relayv1.InstanceLeaseTTL
}

func canonicalRequired(value string) bool {
	return value != "" && value == strings.TrimSpace(value)
}

type sessionRequest interface {
	GetRelayId() string
	GetBootId() string
	GetNetworkId() string
	GetNodeId() string
	GetEpoch() int64
}

// sessionFromRequest requires the caller to authorize relay_id first.
func sessionFromRequest(request sessionRequest) (store.Session, error) {
	lease := store.Session{
		RelayID: request.GetRelayId(), BootID: request.GetBootId(),
		NetworkID: request.GetNetworkId(), NodeID: request.GetNodeId(), Epoch: request.GetEpoch(),
	}
	if !canonicalRequired(lease.BootID) || !canonicalRequired(lease.NetworkID) || !canonicalRequired(lease.NodeID) || lease.Epoch <= 0 {
		return store.Session{}, status.Error(codes.InvalidArgument, "session identity and epoch are required")
	}
	return lease, nil
}

func (s *Server) WatchAccessChanges(req *relayapi.WatchAccessChangesRequest, stream relayapi.RelayControl_WatchAccessChangesServer) error {
	ctx := stream.Context()
	if err := s.authorizeRelayIdentity(ctx, req.GetRelayId()); err != nil {
		return err
	}
	if !canonicalRequired(req.GetBootId()) {
		return status.Error(codes.InvalidArgument, "invalid boot")
	}
	if s.ForwardAccess == nil {
		return status.Error(codes.Unavailable, "access stream unavailable")
	}
	deadline, err := s.Store.InstanceDeadline(ctx, req.RelayId, req.BootId)
	if err != nil {
		return mapStoreError(err)
	}
	return s.ForwardAccess(ctx, req.AfterRevision, func(data []byte) error {
		if !time.Now().Before(deadline) {
			next, err := s.Store.InstanceDeadline(ctx, req.RelayId, req.BootId)
			if err != nil {
				return mapStoreError(err)
			}
			deadline = next
		}
		return stream.Send(&relayapi.WatchAccessChangesResponse{CoordinatorEvent: data})
	})
}
