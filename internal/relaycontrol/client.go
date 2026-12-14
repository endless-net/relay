package relaycontrol

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	device "github.com/endless-net/relay/api/wire"

	relayapi "github.com/endless-net/relay/api/relay/v1"
	relayv1 "github.com/endless-net/relay/internal/grpcwire"
	"github.com/endless-net/relay/internal/relay"
	"github.com/endless-net/relay/internal/tlsconfig"
	protocolv1 "github.com/endless-net/relay/internal/wire"
	"go.opentelemetry.io/otel"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type PeerUpdater interface {
	UpdatePeers([]*relayapi.RelayInstance)
}

var (
	ErrLeaseExpired       = errors.New("relay instance lease expired")
	ErrRegistrationFenced = errors.New("relay registration fenced")
)

type Client struct {
	Fence func()

	RelayID  string
	BootID   string
	MeshAddr string
	Control  relayapi.RelayControlClient
	Peers    PeerUpdater

	Reconcile         func(context.Context, func(context.Context) ([]relay.SessionLease, error)) error
	HeartbeatInterval time.Duration
	InstanceTTL       time.Duration
	FencingGrace      time.Duration

	mu           sync.RWMutex
	trustBundle  protocolv1.SigningTrustBundle
	leaseExpires time.Time
	trustAt      time.Time
	cacheMu      sync.Mutex
	routes       map[string]routeEntry
}

func Dial(address string, tlsConfig *tls.Config) (*grpc.ClientConn, error) {
	if strings.TrimSpace(address) == "" {
		return nil, errors.New("relay Coordinator address is required")
	}
	if tlsConfig == nil {
		return nil, errors.New("relay Coordinator mTLS configuration is required")
	}
	peerSlots := make(chan struct{}, 96)
	lifeSlots := make(chan struct{}, 32)
	retry := backoff.DefaultConfig
	retry.MaxDelay = 2 * time.Second
	return grpc.NewClient(address, grpc.WithConnectParams(grpc.ConnectParams{Backoff: retry, MinConnectTimeout: 2 * time.Second}), grpc.WithTransportCredentials(tlsconfig.GRPCCredentials(tlsConfig)), grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		slots := lifeSlots
		if strings.HasSuffix(method, "/AuthorizePeer") {
			slots = peerSlots
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return status.Error(codes.ResourceExhausted, "rpc_capacity")
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		ctx, span := otel.Tracer("relay/control").Start(ctx, "relay.control.request")
		defer span.End()
		carrier := propagation.MapCarrier{}
		otel.GetTextMapPropagator().Inject(ctx, carrier)
		for key, value := range carrier {
			ctx = metadata.AppendToOutgoingContext(ctx, key, value)
		}
		var remote peer.Peer
		opts = append(opts, grpc.Peer(&remote))
		if e := invoke(ctx, method, req, reply, conn, opts...); e != nil {
			span.SetStatus(otelcodes.Error, "control_request_failed")
			return e
		}
		verified, ok := remote.AuthInfo.(credentials.TLSInfo)
		if !ok {
			return status.Error(codes.Unauthenticated, "control_tls_required")
		}
		if _, e := tlsconfig.PeerID(verified.State); e != nil {
			return status.Error(codes.Unauthenticated, "control_peer_expired")
		}
		return nil
	}))
}

func (c *Client) Run(ctx context.Context) error {
	workerCtx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	var worker sync.WaitGroup
	worker.Go(func() { result <- c.run(workerCtx) })
	defer func() { cancel(); worker.Wait() }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-result:
			return err
		case <-ticker.C:
			expiry := c.currentLeaseExpiry()
			if !expiry.IsZero() && !time.Now().Before(expiry.Add(c.fencingGrace())) {
				if c.Fence != nil {
					c.Fence()
				}
				return ErrLeaseExpired
			}
		}
	}
}
func (c *Client) Ready() bool { return time.Now().Before(c.currentLeaseExpiry()) }

func (c *Client) register(ctx context.Context) error {
	started := time.Now()
	attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
	response, err := c.Control.RegisterInstance(attempt, &relayapi.RegisterInstanceRequest{RelayId: c.RelayID, BootId: c.BootID, MeshAddr: c.MeshAddr})
	cancel()
	if err == nil {
		if err := rejectResponse(response); err != nil {
			return err
		}
		return c.acceptCoordinatorState(response.GetPeers(), response.GetLeaseExpiresUnixNano(), response.GetRelayTrustBundle(), started)
	}
	// Never replay an ambiguous registration. A heartbeat can only confirm
	// the same still-live boot. A fenced candidate needs a new generation.
	for err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch status.Code(err) {
		case codes.FailedPrecondition:
			return ErrRegistrationFenced
		case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
				err = c.heartbeat(ctx)
			}
		default:
			return err
		}
	}
	return nil
}

func (c *Client) heartbeat(ctx context.Context) error {
	started := time.Now()
	attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response, err := c.Control.HeartbeatInstance(attempt, &relayapi.HeartbeatInstanceRequest{RelayId: c.RelayID, BootId: c.BootID})
	if err != nil {
		return err
	}
	if err = rejectResponse(response); err != nil {
		return err
	}
	return c.acceptCoordinatorState(response.GetPeers(), response.GetLeaseExpiresUnixNano(), response.GetRelayTrustBundle(), started)
}

func (c *Client) run(ctx context.Context) error {
	if c.Control == nil || c.Peers == nil || !canonicalRequired(c.RelayID) || !canonicalRequired(c.BootID) || !canonicalRequired(c.MeshAddr) {
		return errors.New("relay control client is not configured")
	}
	if err := c.register(ctx); err != nil {
		return err
	}
	needsReconcile := true
	ticker := time.NewTicker(c.heartbeatInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			err := c.heartbeat(ctx)
			if err == nil && needsReconcile && c.Reconcile != nil {
				reconcileCtx, stop := context.WithTimeout(ctx, c.instanceTTL())
				err = c.Reconcile(reconcileCtx, c.registrations)
				stop()
			}
			needsReconcile = err != nil
			if errors.Is(err, errClockUntrusted) || errors.Is(err, ErrLeaseExpired) {
				return err
			}
			if err != nil && time.Now().UTC().After(c.currentLeaseExpiry().Add(c.fencingGrace())) {
				return ErrLeaseExpired
			}
		}
	}
}

func (c *Client) TrustBundle() (protocolv1.SigningTrustBundle, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.trustAt.IsZero() || time.Since(c.trustAt) >= 10*time.Second {
		return protocolv1.SigningTrustBundle{}, errors.New("relay trust is stale")
	}
	if err := c.trustBundle.Validate(); err != nil {
		return protocolv1.SigningTrustBundle{}, errors.New("relay trust bundle is unavailable")
	}
	bundle := c.trustBundle
	bundle.Keys = append([]protocolv1.SigningTrustKey(nil), c.trustBundle.Keys...)
	return bundle, nil
}

func (c *Client) AcquireSession(ctx context.Context, credential device.Credential) (relay.SessionLease, error) {
	response, err := c.Control.AcquireSession(ctx, &relayapi.AcquireSessionRequest{RelayId: c.RelayID, BootId: c.BootID, NetworkId: credential.NetworkID, NodeId: credential.NodeID})
	if err != nil {
		return relay.SessionLease{}, err
	}
	if err := rejectResponse(response); err != nil {
		return relay.SessionLease{}, err
	}
	if response.GetEpoch() <= 0 {
		return relay.SessionLease{}, errors.New("relay Coordinator returned an invalid session epoch")
	}
	return relay.SessionLease{NetworkID: credential.NetworkID, NodeID: credential.NodeID, RelayID: c.RelayID, BootID: c.BootID, Epoch: response.GetEpoch()}, nil
}

func (c *Client) ReleaseSession(ctx context.Context, lease relay.SessionLease) error {
	response, err := c.Control.ReleaseSession(ctx, &relayapi.ReleaseSessionRequest{RelayId: c.RelayID, BootId: c.BootID, NetworkId: lease.NetworkID, NodeId: lease.NodeID, Epoch: lease.Epoch})
	if err != nil {
		return err
	}
	return rejectResponse(response)
}

func (c *Client) authorizePeerRPC(ctx context.Context, credential device.Credential, sourceEpoch int64, peerNetworkID, peerID string) (relay.PeerRoute, error) {
	response, err := c.Control.AuthorizePeer(ctx, &relayapi.AuthorizePeerRequest{RelayId: c.RelayID, BootId: c.BootID, NetworkId: credential.NetworkID, NodeId: credential.NodeID, PeerId: peerID, PeerNetworkId: peerNetworkID, SourceEpoch: sourceEpoch})
	if err != nil {
		return relay.PeerRoute{}, mapPeerAuthorizationError(err)
	}
	if err := rejectResponse(response); err != nil {
		return relay.PeerRoute{}, err
	}
	if !canonicalRequired(response.GetDestinationRelayId()) || !canonicalRequired(response.GetDestinationBootId()) || response.GetDestinationEpoch() <= 0 {
		return relay.PeerRoute{}, errors.New("relay Coordinator returned an invalid destination route")
	}
	return relay.PeerRoute{RelayID: response.GetDestinationRelayId(), BootID: response.GetDestinationBootId(), Epoch: response.GetDestinationEpoch()}, nil
}

func mapPeerAuthorizationError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", relay.ErrControlUnavailable, err)
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		return fmt.Errorf("%w: %v", relay.ErrControlUnavailable, err)
	default:
		return err
	}
}

func (c *Client) acceptCoordinatorState(peers []*relayapi.RelayInstance, expiresUnixNano int64, rawBundle *relayapi.SigningTrustBundle, observations ...time.Time) error {
	expires := time.Unix(0, expiresUnixNano).UTC()
	if len(observations) > 0 {
		serverAt := expires.Add(-c.instanceTTL())
		if serverAt.Before(observations[0].Add(-time.Second)) || serverAt.After(time.Now().Add(time.Second)) {
			return errClockUntrusted
		}
	}
	if expiresUnixNano <= 0 || !expires.After(time.Now().UTC()) {
		return errors.New("relay Coordinator returned an invalid instance lease")
	}
	for _, peer := range peers {
		if peer == nil || !canonicalRequired(peer.GetRelayId()) || !canonicalRequired(peer.GetBootId()) || !canonicalRequired(peer.GetMeshAddr()) {
			return errors.New("relay Coordinator returned an invalid peer")
		}
	}
	bundle, err := relayv1.TrustBundleToProtocol(rawBundle)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if !c.leaseExpires.IsZero() && !time.Now().Before(c.leaseExpires.Add(c.fencingGrace())) {
		c.mu.Unlock()
		return ErrLeaseExpired
	}
	c.trustBundle = bundle
	c.trustAt = time.Now().Add(-2 * time.Second)
	if len(observations) > 0 {
		c.trustAt = observations[0]
	}
	c.leaseExpires = time.Now().Add(time.Until(expires.Add(-min(time.Second, c.instanceTTL()/10))))
	c.mu.Unlock()
	c.Peers.UpdatePeers(peers)
	return nil
}

func rejectResponse(response proto.Message) error {
	if response == nil {
		return errors.New("relay Coordinator returned an empty protobuf response")
	}
	return relayv1.RejectUnknownFields(response)
}

func (c *Client) currentLeaseExpiry() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.leaseExpires
}

func (c *Client) heartbeatInterval() time.Duration {
	if c.HeartbeatInterval > 0 {
		return c.HeartbeatInterval
	}
	return 5 * time.Second
}

func (c *Client) fencingGrace() time.Duration {
	if c.FencingGrace > 0 {
		return c.FencingGrace
	}
	return 0
}

func canonicalRequired(value string) bool {
	return value != "" && value == strings.TrimSpace(value)
}

func (c *Client) instanceTTL() time.Duration {
	if c.InstanceTTL > 0 {
		return c.InstanceTTL
	}
	return relayv1.InstanceLeaseTTL
}

var errClockUntrusted = errors.New("control_clock_untrusted")

func (c *Client) registrations(ctx context.Context) ([]relay.SessionLease, error) {
	stream, err := c.Control.ReconcileSessions(ctx, &relayapi.ReconcileSessionsRequest{RelayId: c.RelayID, BootId: c.BootID})
	if err != nil {
		return nil, err
	}
	var registrations []relay.SessionLease
	for {
		row, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return registrations, nil
		}
		if err != nil {
			return nil, err
		}
		if rejectResponse(row) != nil || !canonicalRequired(row.NetworkId) || !canonicalRequired(row.NodeId) || row.Epoch <= 0 {
			return nil, errors.New("invalid registry inventory")
		}
		registrations = append(registrations, relay.SessionLease{NetworkID: row.NetworkId, NodeID: row.NodeId, RelayID: c.RelayID, BootID: c.BootID, Epoch: row.Epoch})
	}
}
