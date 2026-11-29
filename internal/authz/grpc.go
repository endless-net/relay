package authz

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	"connectrpc.com/connect"
	coordinatorrelay "github.com/endless-net/coordinator/api/relay/v1"
	upstream "github.com/endless-net/coordinator/api/relay/v1/upstreamv1connect"

	relayv1 "github.com/endless-net/relay/internal/grpcwire"
	protocolv1 "github.com/endless-net/relay/internal/wire"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GRPCAuthorizer consumes only the published protobuf upstream service. The
// caller supplies a connection authenticated with the exact upstream SPIFFE ID.
type GRPCAuthorizer struct {
	Client upstream.RelayUpstreamServiceClient
}

func (a GRPCAuthorizer) AuthorizePeer(ctx context.Context, networkID, nodeID, peerNetworkID, peerID string) error {
	if !validPeerScope(networkID, nodeID) || !validPeerScope(peerNetworkID, peerID) {
		return errors.New("canonical destination network and peer are required")
	}
	if a.Client == nil {
		return errors.New("upstream gRPC client is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response, err := a.Client.AuthorizePeerPair(ctx, connect.NewRequest(&coordinatorrelay.AuthorizePeerPairRequest{SourceNetworkId: networkID, SourceNodeId: nodeID, PeerId: peerID, PeerNetworkId: peerNetworkID}))
	if err != nil {
		return authorizationError(err)
	}
	if response == nil {
		return errors.New("upstream authorization response is required")
	}
	return relayv1.RejectUnknownFields(response.Msg)
}

func (a GRPCAuthorizer) RelayTrustBundle(ctx context.Context) (protocolv1.SigningTrustBundle, error) {
	if a.Client == nil {
		return protocolv1.SigningTrustBundle{}, errors.New("upstream gRPC client is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response, err := a.Client.GetTrustBundle(ctx, connect.NewRequest(&coordinatorrelay.GetTrustBundleRequest{}))
	if err != nil {
		return protocolv1.SigningTrustBundle{}, err
	}
	if response == nil {
		return protocolv1.SigningTrustBundle{}, errors.New("upstream trust response is required")
	}
	if err := relayv1.RejectUnknownFields(response.Msg); err != nil {
		return protocolv1.SigningTrustBundle{}, err
	}
	return relayv1.TrustBundleToProtocol(response.Msg.GetRelayTrustBundle())
}

func authorizationError(err error) error {
	if connect.CodeOf(err) == connect.CodePermissionDenied || connect.CodeOf(err) == connect.CodeUnauthenticated {
		return ErrDenied
	}
	switch status.Code(err) {
	case codes.PermissionDenied, codes.Unauthenticated:
		return ErrDenied
	default:
		return err
	}
}

func (a GRPCAuthorizer) ForwardAccess(ctx context.Context, after uint64, send func([]byte) error) error {
	stream, err := a.Client.WatchAccess(ctx, connect.NewRequest(&coordinatorrelay.WatchAccessRequest{AfterRevision: after}))
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	for stream.Receive() {
		msg := stream.Msg()
		if err := relayv1.RejectUnknownFields(msg); err != nil {
			return err
		}
		raw, err := proto.Marshal(msg)
		if err != nil {
			return err
		}
		if err := send(raw); err != nil {
			return err
		}
	}
	return stream.Err()
}
