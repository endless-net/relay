package app

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	relayapi "github.com/endless-net/relay/api/relay/v1"
	"github.com/endless-net/relay/internal/budget"
	pb "github.com/endless-net/relay/internal/grpcwire"
	"github.com/endless-net/relay/internal/mesh"
	"github.com/endless-net/relay/internal/relay"
	"github.com/endless-net/relay/internal/relaycontrol"
	"github.com/endless-net/relay/internal/tlsconfig"
	"google.golang.org/grpc"
)

// Generation resources are never reused after losing an instance lease.
type generation struct {
	control *relaycontrol.Client
	access  *relaycontrol.AccessProjection
	mesh    *mesh.Manager
	data    *relay.Server
}

func (g *generation) ready() bool {
	if !g.control.Ready() || !g.access.Ready() {
		return false
	}
	_, err := g.control.TrustBundle()
	return err == nil
}

func (r *Runtime) runGenerations(serverTLS, peerTLS, publicTLS *tls.Config) error {
	for r.ctx.Err() == nil {
		err := r.runGeneration(serverTLS, peerTLS, publicTLS)
		if !errors.Is(err, relaycontrol.ErrLeaseExpired) && !errors.Is(err, relaycontrol.ErrRegistrationFenced) {
			return err
		}
		if errors.Is(err, relaycontrol.ErrLeaseExpired) {
			r.telemetry.log("lease_expired", "")
		}
		select {
		case <-r.ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (r *Runtime) runGeneration(serverTLS, peerTLS, publicTLS *tls.Config) error {
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	listener, err := listenLimited(ctx, r.c.MeshListen, 64)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	boot := hex.EncodeToString(raw)
	g := new(generation)
	g.control = &relaycontrol.Client{RelayID: r.c.ID, BootID: boot, MeshAddr: r.c.MeshAddress, Control: relayapi.NewRelayControlClient(r.client)}
	projection := new(relaycontrol.AccessProjection)
	g.access = projection
	g.data = &relay.Server{DeviceIssuer: r.c.DeviceIssuer, PublicEndpoint: r.c.PublicEndpoint, AccessAllowed: projection.Allowed, AccessExisting: projection.PermitsExisting, Addr: r.c.Listen, TLSConfig: publicTLS, RelayID: r.c.ID, TrustBundleProvider: g.control.TrustBundle, Control: g.control, Metrics: r.stats, AuthTimeout: 5 * time.Second, QueueBudget: &budget.Bytes{Limit: 64 << 20}}
	g.mesh = mesh.NewManager(ctx, r.c.ID, boot, peerTLS, g.data.DeliverRemote)
	g.mesh.QueueBudget = g.data.QueueBudget
	g.data.Mesh = g.mesh
	g.control.Fence = g.data.Fence
	g.control.Reconcile = g.data.Reconcile
	g.control.Peers = g.mesh
	server := grpc.NewServer(grpc.Creds(tlsconfig.GRPCCredentials(serverTLS)), grpc.ConnectionTimeout(5*time.Second), grpc.MaxRecvMsgSize(147456), grpc.MaxConcurrentStreams(1), grpc.StreamInterceptor(pb.RejectUnknownStreamServerInterceptor))
	relayapi.RegisterRelayMeshServer(server, g.mesh)

	var wg sync.WaitGroup
	// Each worker reports exactly once. Shutdown never waits on an unread result.
	results := make(chan error, 4)
	start := func(f func() error) { wg.Go(func() { results <- f() }) }
	r.current.Store(g)
	defer func() {
		r.current.Store(nil)
		cancel()
		g.data.Fence()
		server.Stop()
		g.mesh.Close()
		wg.Wait()
	}()
	start(func() error { return server.Serve(listener) })
	start(func() error { return g.control.Run(ctx) })
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	watching := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-results:
			return err
		case <-ticker.C:
			if !watching && g.control.Ready() {
				watching = true
				start(func() error {
					return g.control.RunAccess(ctx, projection, func() { g.data.EnforceSessionAccess(projection.SocketAllowed) })
				})
			}
			if g.ready() {
				start(func() error {
					err := g.data.ListenAndServe(ctx)
					// The watchdog may close the listener before Run finishes joining its worker.
					if ctx.Err() == nil && !g.control.Ready() {
						return relaycontrol.ErrLeaseExpired
					}
					return err
				})
				ticker.Stop()
				select {
				case <-ctx.Done():
					return ctx.Err()
				case err := <-results:
					return err
				}
			}
		}
	}
}
