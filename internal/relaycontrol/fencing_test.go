package relaycontrol

import (
	"context"
	"crypto/mldsa"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	relayapi "github.com/endless-net/relay/api/relay/v1"
	relayv1 "github.com/endless-net/relay/internal/grpcwire"
	protocolv1 "github.com/endless-net/relay/internal/wire"
	"google.golang.org/grpc"
)

type auditHungControl struct {
	relayapi.RelayControlClient

	bundle  *relayapi.SigningTrustBundle
	entered chan struct{}
}

func (a *auditHungControl) RegisterInstance(context.Context, *relayapi.RegisterInstanceRequest, ...grpc.CallOption) (*relayapi.RegisterInstanceResponse, error) {
	return &relayapi.RegisterInstanceResponse{LeaseExpiresUnixNano: time.Now().Add(40 * time.Millisecond).UnixNano(), RelayTrustBundle: a.bundle}, nil
}
func (a *auditHungControl) HeartbeatInstance(ctx context.Context, _ *relayapi.HeartbeatInstanceRequest, _ ...grpc.CallOption) (*relayapi.HeartbeatInstanceResponse, error) {
	close(a.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestRegressionHungHeartbeatMustFence(t *testing.T) {
	bundle, err := protocolv1.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(make([]byte, mldsa.MLDSA65PublicKeySize)))
	if err != nil {
		t.Fatal(err)
	}
	stub := &auditHungControl{bundle: relayv1.TrustBundleFromProtocol(bundle), entered: make(chan struct{})}
	c := &Client{RelayID: "r", BootID: "b", MeshAddr: "r:9444", Control: stub, Peers: peerUpdaterFunc(func([]*relayapi.RelayInstance) {}), InstanceTTL: 40 * time.Millisecond, HeartbeatInterval: time.Millisecond, FencingGrace: time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	select {
	case <-stub.entered:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("heartbeat did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrLeaseExpired) {
			t.Fatal(err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Error("Run blocked in heartbeat past instance lease plus grace")
	}
	cancel()
}

type uncertainControl struct {
	relayapi.RelayControlClient
	calls  int
	boot   string
	bundle *relayapi.SigningTrustBundle
}

func (u *uncertainControl) RegisterInstance(_ context.Context, req *relayapi.RegisterInstanceRequest, _ ...grpc.CallOption) (*relayapi.RegisterInstanceResponse, error) {
	u.calls++
	u.boot = req.BootId
	return nil, status.Error(codes.Unavailable, "reply lost")
}

func (u *uncertainControl) HeartbeatInstance(_ context.Context, req *relayapi.HeartbeatInstanceRequest, _ ...grpc.CallOption) (*relayapi.HeartbeatInstanceResponse, error) {
	if req.BootId != u.boot || u.bundle == nil {
		return nil, status.Error(codes.FailedPrecondition, "fenced")
	}
	return &relayapi.HeartbeatInstanceResponse{LeaseExpiresUnixNano: time.Now().Add(relayv1.InstanceLeaseTTL).UnixNano(), RelayTrustBundle: u.bundle}, nil
}

func TestRegistrationReconcilesUnknownOutcome(t *testing.T) {
	bundle, err := protocolv1.NewSigningTrustBundle(base64.RawURLEncoding.EncodeToString(make([]byte, mldsa.MLDSA65PublicKeySize)))
	if err != nil {
		t.Fatal(err)
	}
	for _, confirmed := range []bool{false, true} {
		stub := new(uncertainControl)
		if confirmed {
			stub.bundle = relayv1.TrustBundleFromProtocol(bundle)
		}
		c := &Client{BootID: "candidate", Control: stub, Peers: peerUpdaterFunc(func([]*relayapi.RelayInstance) {})}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		err := c.register(ctx)
		cancel()
		if stub.calls != 1 || c.Ready() != confirmed || confirmed && err != nil || !confirmed && !errors.Is(err, ErrRegistrationFenced) {
			t.Fatal(stub.calls, c.Ready(), err)
		}
		if confirmed {
			c.leaseExpires = time.Now().Add(-time.Second)
			if err := c.heartbeat(t.Context()); !errors.Is(err, ErrLeaseExpired) || c.Ready() {
				t.Fatal("late heartbeat revived expired boot", err)
			}
		}
	}
}
