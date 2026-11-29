package relaycoordinator

import (
	"context"
	"testing"
	"time"

	relayapi "github.com/endless-net/relay/api/relay/v1"
	"github.com/endless-net/relay/internal/authz"
	"github.com/endless-net/relay/internal/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type scopedAuthorizer struct{ allowAuthorizer }

func (scopedAuthorizer) AuthorizePeer(_ context.Context, sourceNetwork, sourceNode, network, node string) error {
	if sourceNetwork != "source-network" || sourceNode != "source" || network != "destination-network" || node != "same-node" {
		return authz.ErrDenied
	}
	return nil
}

func TestAuthorizePeerResolvesExplicitDestinationNetwork(t *testing.T) {
	ctx := relayContext(t, "relay-a")
	storage := store.NewMemory()
	for _, relay := range []string{"relay-a", "relay-b"} {
		if _, _, err := storage.RegisterInstance(ctx, store.Instance{RelayID: relay, BootID: "boot", MeshAddr: relay + ":9444"}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	source, err := storage.AcquireSession(ctx, store.Session{NetworkID: "source-network", NodeID: "source", RelayID: "relay-a", BootID: "boot"})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct{ network, relay string }{{"source-network", "relay-a"}, {"destination-network", "relay-b"}} {
		if _, err := storage.AcquireSession(ctx, store.Session{NetworkID: pair.network, NodeID: "same-node", RelayID: pair.relay, BootID: "boot"}); err != nil {
			t.Fatal(err)
		}
	}
	server := &Server{Store: storage, Authorizer: scopedAuthorizer{}}
	request := &relayapi.AuthorizePeerRequest{RelayId: "relay-a", BootId: "boot", SourceEpoch: source.Epoch, NetworkId: source.NetworkID, NodeId: source.NodeID, PeerNetworkId: "destination-network", PeerId: "same-node"}
	result, err := server.AuthorizePeer(ctx, request)
	if err != nil || result.GetDestinationRelayId() != "relay-b" || result.GetDestinationEpoch() <= 0 {
		t.Fatalf("wrong scoped destination: %v, %v", result, err)
	}
	request.PeerNetworkId = "source-network"
	if _, err := server.AuthorizePeer(ctx, request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("network substitution: %v", err)
	}
	request.PeerNetworkId = ""
	if _, err := server.AuthorizePeer(ctx, request); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing destination network: %v", err)
	}
	request.PeerNetworkId = "destination-network"
	request.SourceEpoch++
	if _, err := server.AuthorizePeer(ctx, request); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("source epoch substitution: %v", err)
	}
}
