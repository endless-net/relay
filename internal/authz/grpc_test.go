package authz

import (
	"context"
	"crypto/mldsa"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
	coordinatorrelay "github.com/endless-net/coordinator/api/relay/v1"
	upstream "github.com/endless-net/coordinator/api/relay/v1/upstreamv1connect"
	pb "github.com/endless-net/relay/internal/grpcwire"
	wire "github.com/endless-net/relay/internal/wire"
	"google.golang.org/protobuf/encoding/protowire"
)

type upstreamStub struct {
	upstream.RelayUpstreamServiceClient
	pair  func(context.Context, *connect.Request[coordinatorrelay.AuthorizePeerPairRequest]) (*connect.Response[coordinatorrelay.AuthorizePeerPairResponse], error)
	trust func(context.Context, *connect.Request[coordinatorrelay.GetTrustBundleRequest]) (*connect.Response[coordinatorrelay.GetTrustBundleResponse], error)
}

func (s upstreamStub) AuthorizePeerPair(ctx context.Context, r *connect.Request[coordinatorrelay.AuthorizePeerPairRequest]) (*connect.Response[coordinatorrelay.AuthorizePeerPairResponse], error) {
	return s.pair(ctx, r)
}
func (s upstreamStub) GetTrustBundle(ctx context.Context, r *connect.Request[coordinatorrelay.GetTrustBundleRequest]) (*connect.Response[coordinatorrelay.GetTrustBundleResponse], error) {
	return s.trust(ctx, r)
}

func TestCanonicalUpstreamCarriesContextAndDeadline(t *testing.T) {
	called := false
	a := GRPCAuthorizer{Client: upstreamStub{pair: func(ctx context.Context, r *connect.Request[coordinatorrelay.AuthorizePeerPairRequest]) (*connect.Response[coordinatorrelay.AuthorizePeerPairResponse], error) {
		called = true
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Second {
			t.Fatal("missing bounded deadline")
		}
		if r.Msg.PeerNetworkId != "destination" || r.Msg.PeerId != "peer" || r.Msg.SourceNetworkId != "source" {
			t.Fatal("context lost")
		}
		return connect.NewResponse(&coordinatorrelay.AuthorizePeerPairResponse{}), nil
	}}}
	if e := a.AuthorizePeer(t.Context(), "source", "node", "destination", "peer"); e != nil || !called {
		t.Fatal(e)
	}
	called = false
	if e := a.AuthorizePeer(t.Context(), "source", "node", " destination", "peer"); e == nil || called {
		t.Fatal("noncanonical scope reached authority")
	}
}

func TestDenyAndUnknownResponsesDoNotGrant(t *testing.T) {
	a := GRPCAuthorizer{Client: upstreamStub{pair: func(context.Context, *connect.Request[coordinatorrelay.AuthorizePeerPairRequest]) (*connect.Response[coordinatorrelay.AuthorizePeerPairResponse], error) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("deny"))
	}}}
	if !errors.Is(a.AuthorizePeer(t.Context(), "source", "node", "dest", "peer"), ErrDenied) {
		t.Fatal("deny changed to allow")
	}
	a.Client = upstreamStub{pair: func(context.Context, *connect.Request[coordinatorrelay.AuthorizePeerPairRequest]) (*connect.Response[coordinatorrelay.AuthorizePeerPairResponse], error) {
		r := &coordinatorrelay.AuthorizePeerPairResponse{}
		r.ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 99, protowire.VarintType), 1))
		return connect.NewResponse(r), nil
	}}
	if a.AuthorizePeer(t.Context(), "source", "node", "dest", "peer") == nil {
		t.Fatal("unknown response accepted")
	}
	if (GRPCAuthorizer{}).AuthorizePeer(t.Context(), "source", "node", "dest", "peer") == nil {
		t.Fatal("missing authority granted")
	}
}

func TestTrustProjectionUsesRelayOwnedTypes(t *testing.T) {
	bundle, e := wire.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(make([]byte, mldsa.MLDSA65PublicKeySize)))
	if e != nil {
		t.Fatal(e)
	}
	a := GRPCAuthorizer{Client: upstreamStub{trust: func(context.Context, *connect.Request[coordinatorrelay.GetTrustBundleRequest]) (*connect.Response[coordinatorrelay.GetTrustBundleResponse], error) {
		return connect.NewResponse(&coordinatorrelay.GetTrustBundleResponse{RelayTrustBundle: pb.TrustBundleFromProtocol(bundle)}), nil
	}}}
	got, e := a.RelayTrustBundle(t.Context())
	if e != nil || got.ActiveKeyID != bundle.ActiveKeyID {
		t.Fatal("projection mismatch", e)
	}
}
