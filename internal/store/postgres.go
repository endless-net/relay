package store

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/endless-net/relay/internal/storage/migrations"
	db "github.com/endless-net/relay/internal/store/storedb"
	"github.com/endless-net/relay/internal/tlsconfig"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

type Postgres struct {
	pool         *pgxpool.Pool
	q            *db.Queries
	stopRotation context.CancelFunc
	rotationDone chan struct{}
}

func OpenPostgres(ctx context.Context, dsn string, transport tlsconfig.DatabaseTransport) (*Postgres, error) {
	input, err := databaseDSN(dsn, transport.TLSConfig)
	if err != nil {
		return nil, err
	}
	c, e := pgxpool.ParseConfig(input)
	if e != nil {
		return nil, errors.New("registry_config")
	}
	if e = secureConfig(c.ConnConfig, transport.TLSConfig); e != nil {
		return nil, e
	}
	c.ConnConfig.Tracer = queryTracer{}
	c.BeforeConnect = transportFreezer(transport)
	if transport.VerifyLease == nil {
		c.AfterConnect = bindDatabasePeer
	}
	c.AfterRelease = func(conn *pgx.Conn) bool { return reusableIdentity(conn, transport) }
	c.PrepareConn = func(_ context.Context, conn *pgx.Conn) (bool, error) { return c.AfterRelease(conn), nil }
	c.MaxConns = 16
	c.MinConns = 0
	c.ConnConfig.ConnectTimeout = 2 * time.Second
	p, e := pgxpool.NewWithConfig(ctx, c)
	if e != nil {
		return nil, errors.New("registry_open")
	}
	x := &Postgres{pool: p, q: db.New(p)}
	if e = x.Ping(ctx); e != nil {
		p.Close()
		return nil, e
	}
	if transport.VerifyLease != nil {
		rotation, cancel := context.WithCancel(context.Background())
		x.stopRotation = cancel
		x.rotationDone = make(chan struct{})
		go func() {
			defer close(x.rotationDone)
			x.refreshRegistryPool(rotation, c, transport)
		}()
	}
	return x, nil
}

// Migrate is an explicit domain operation, separate from runtime startup.
func Migrate(ctx context.Context, dsn string, transport tlsconfig.DatabaseTransport) error {
	input, err := databaseDSN(dsn, transport.TLSConfig)
	if err != nil {
		return err
	}
	c, e := pgx.ParseConfig(input)
	if e != nil {
		return errors.New("registry_config")
	}
	if e = secureConfig(c, transport.TLSConfig); e != nil {
		return e
	}
	c.ConnectTimeout = 2 * time.Second
	options := []stdlib.OptionOpenDB{stdlib.OptionBeforeConnect(transportFreezer(transport))}
	if transport.VerifyLease == nil {
		options = append(options, stdlib.OptionAfterConnect(bindDatabasePeer))
	}
	pool := stdlib.OpenDB(*c, options...)
	defer func() { _ = pool.Close() }()
	pool.SetMaxOpenConns(1)

	provider, e := goose.NewProvider(goose.DialectPostgres, pool, migrations.Files)
	if e != nil {
		return e
	}
	_, e = provider.Up(ctx)
	return e
}
func (p *Postgres) Close() {
	if p.stopRotation != nil {
		p.stopRotation()
		<-p.rotationDone
	}
	p.pool.Close()
}
func (p *Postgres) Ping(ctx context.Context) error {
	return checkRegistry(ctx, p.ping)
}

func (p *Postgres) ping(ctx context.Context) error {
	return p.pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		started := time.Now()
		readiness, err := db.New(conn).RegistryReadiness(ctx)
		if registryProbeError(err) == errRegistryTransport {
			_ = conn.Conn().Close(ctx)
		}
		if err != nil {
			return err
		}
		if !registryClockWithinWindow(started, readiness.ObservedAt, time.Now()) {
			return errRegistryClock
		}
		if !readiness.Permitted {
			return errRegistryUnavailable
		}
		return nil
	})
}
func (p *Postgres) RegisterInstance(ctx context.Context, i Instance, ttl time.Duration) ([]Instance, time.Time, error) {
	if e := validateInstance(i); e != nil {
		return nil, time.Time{}, e
	}
	ctx, c := context.WithTimeout(ctx, 2*time.Second)
	defer c()
	now := time.Now()
	expires := now.Add(ttl)
	tx, e := p.pool.Begin(ctx)
	if e != nil {
		return nil, time.Time{}, e
	}
	defer rollback(tx)()
	q := p.q.WithTx(tx)
	if e = q.LockRegistry(ctx); e != nil {
		return nil, time.Time{}, e
	}
	current, readErr := q.LockInstance(ctx, i.RelayID)
	if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
		return nil, time.Time{}, readErr
	}
	if readErr == nil && current.BootID == i.BootID && current.MeshAddr != i.MeshAddr {
		return nil, time.Time{}, ErrFenced
	}
	if readErr != nil || current.BootID != i.BootID {
		if _, e = q.KnownBoot(ctx, db.KnownBootParams{RelayID: i.RelayID, BootID: i.BootID}); e == nil {
			return nil, time.Time{}, ErrFenced
		} else if !errors.Is(e, pgx.ErrNoRows) {
			return nil, time.Time{}, e
		}
		count, e := q.InstanceCount(ctx)
		if e != nil {
			return nil, time.Time{}, e
		}
		if readErr != nil && count >= 64 {
			return nil, time.Time{}, errors.New("registry_capacity")
		}
	}
	if _, e = q.Register(ctx, db.RegisterParams{RelayID: i.RelayID, BootID: i.BootID, MeshAddr: i.MeshAddr, Expires: expires, NowAt: now}); e != nil {
		return nil, time.Time{}, storeError(e, ErrFenced)
	}
	if e = q.RecordBoot(ctx, db.RecordBootParams{RelayID: i.RelayID, BootID: i.BootID}); e != nil {
		return nil, time.Time{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return nil, time.Time{}, e
	}

	peers, e := p.activePeers(ctx, i.RelayID, now)
	return peers, expires, e
}
func (p *Postgres) HeartbeatInstance(ctx context.Context, id, boot string, ttl time.Duration) ([]Instance, time.Time, error) {
	ctx, c := context.WithTimeout(ctx, 2*time.Second)
	defer c()
	now := time.Now()
	expires := now.Add(ttl)
	_, e := p.q.Heartbeat(ctx, db.HeartbeatParams{RelayID: id, BootID: boot, Expires: expires, NowAt: now})
	if e != nil {
		return nil, time.Time{}, storeError(e, ErrFenced)
	}
	peers, e := p.activePeers(ctx, id, now)
	return peers, expires, e
}
func (p *Postgres) AcquireSession(ctx context.Context, s Session) (Session, error) {
	if e := validateSession(s); e != nil {
		return Session{}, e
	}
	ctx, c := context.WithTimeout(ctx, 2*time.Second)
	defer c()
	tx, e := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return Session{}, e
	}
	defer func() {
		clean, c := context.WithTimeout(context.Background(), time.Second)
		defer c()
		_ = tx.Rollback(clean)
	}()
	q := p.q.WithTx(tx)
	i, e := q.LockInstance(ctx, s.RelayID)
	now := time.Now()
	if e != nil {
		return Session{}, storeError(e, ErrFenced)
	}
	if i.BootID != s.BootID || !now.Before(i.LeaseExpiresAt) {
		return Session{}, ErrFenced
	}
	count, e := q.ActiveSessionCount(ctx, db.ActiveSessionCountParams{RelayID: s.RelayID, BootID: s.BootID})
	if e != nil {
		return Session{}, e
	}
	if count >= 1000 {
		return Session{}, errors.New("session_capacity")
	}
	row, e := q.Acquire(ctx, db.AcquireParams{NetworkID: s.NetworkID, NodeID: s.NodeID, RelayID: s.RelayID, BootID: s.BootID, NowAt: now})
	if e != nil {
		return Session{}, storeError(e, ErrSessionFenced)
	}
	if e = tx.Commit(ctx); e != nil {
		return Session{}, e
	}
	return sessionRow(row), nil
}
func (p *Postgres) BootSessions(ctx context.Context, id, boot string) ([]Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer rollback(tx)()
	q := p.q.WithTx(tx)
	instance, err := q.ReadInstance(ctx, id)
	if err != nil {
		return nil, storeError(err, ErrFenced)
	}
	if instance.BootID != boot || !time.Now().Before(instance.LeaseExpiresAt) {
		return nil, ErrFenced
	}
	rows, err := q.BootSessions(ctx, db.BootSessionsParams{RelayID: id, BootID: boot})
	if err != nil {
		return nil, err
	}
	result := make([]Session, len(rows))
	for i, row := range rows {
		result[i] = sessionRow(row)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}
func (p *Postgres) ReleaseSession(ctx context.Context, s Session) error {
	ctx, c := context.WithTimeout(ctx, 2*time.Second)
	defer c()
	return p.q.Release(ctx, db.ReleaseParams{NetworkID: s.NetworkID, NodeID: s.NodeID, RelayID: s.RelayID, BootID: s.BootID, Epoch: s.Epoch})
}
func (p *Postgres) ResolveSession(ctx context.Context, network, node string, now time.Time) (Session, error) {
	ctx, c := context.WithTimeout(ctx, 2*time.Second)
	defer c()
	row, e := p.q.Resolve(ctx, db.ResolveParams{NetworkID: network, NodeID: node, NowAt: now})
	return sessionRow(row), storeError(e, ErrSessionMissing)
}
func (p *Postgres) activePeers(ctx context.Context, id string, now time.Time) ([]Instance, error) {
	rows, e := p.q.Peers(ctx, db.PeersParams{RelayID: id, NowAt: now})
	out := make([]Instance, 0, len(rows))
	for _, r := range rows {
		out = append(out, Instance{r.RelayID, r.BootID, r.MeshAddr, r.LeaseExpiresAt})
	}
	return out, e
}
func sessionRow(r db.NodeSessionLease) Session {
	return Session{r.NetworkID, r.NodeID, r.RelayID, r.BootID, r.Epoch, r.Released}
}
func storeError(e, fenced error) error {
	if errors.Is(e, pgx.ErrNoRows) {
		return fenced
	}
	return e
}

func rollback(tx pgx.Tx) func() {
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	}
}

var databaseDNSLabel = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// DirectPostgresHost accepts one certificate-authenticated PostgreSQL DNS target.
func DirectPostgresHost(dsn string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") ||
		parsed.User == nil || parsed.User.Username() == "" || parsed.Fragment != "" ||
		parsed.Path == "" || parsed.Path == "/" || strings.Contains(parsed.Path[1:], "/") {
		return "", errors.New("registry_config")
	}
	host := parsed.Hostname()
	if len(host) > 253 || net.ParseIP(host) != nil {
		return "", errors.New("registry_config")
	}
	for _, label := range strings.Split(host, ".") {
		if !databaseDNSLabel.MatchString(label) {
			return "", errors.New("registry_config")
		}
	}
	if _, present := parsed.User.Password(); present {
		return "", errors.New("registry_config")
	}
	params, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return "", errors.New("registry_config")
	}
	for key, values := range params {
		if key != "sslmode" || len(values) != 1 || (values[0] != "require" && values[0] != "verify-full") {
			return "", errors.New("registry_config")
		}
	}
	return host, nil
}

func databaseDSN(dsn string, transport *tls.Config) (string, error) {
	if transport == nil || transport.ServerName == "" {
		return dsn, nil
	}
	host, err := DirectPostgresHost(dsn)
	if err != nil || host != transport.ServerName || os.Getenv("PGSERVICE") != "" {
		return "", errors.New("registry_config")
	}
	parsed, _ := url.Parse(dsn)
	if parsed.Port() == "" {
		parsed.Host = net.JoinHostPort(host, "5432")
	}
	// Use TLS from Workload API, not pgx's ambient TLS files. secureConfig
	// installs verified TLS before the returned configuration can open a socket.
	parsed.RawQuery = (url.Values{
		"sslmode": {"disable"}, "password": {""}, "passfile": {""},
		"target_session_attrs": {"any"}, "sslnegotiation": {"postgres"},
		"require_auth": {"none"}, "channel_binding": {"disable"},
		"min_protocol_version": {"3.0"}, "max_protocol_version": {"3.0"},
		"connect_timeout": {"2"}, "options": {""},
	}).Encode()
	return parsed.String(), nil
}

func secureConfig(c *pgx.ConnConfig, transport *tls.Config) error {
	if transport == nil || transport.MinVersion != tls.VersionTLS13 || transport.GetClientCertificate == nil || (transport.VerifyPeerCertificate == nil && transport.VerifyConnection == nil) {
		return errors.New("registry_spiffe_tls_required")
	}
	if transport.ServerName != "" {
		if c.Host != transport.ServerName || c.Password != "" {
			return errors.New("registry_config")
		}
		c.SSLNegotiation = "postgres"
		c.RequireAuth, c.ChannelBinding = "none", "disable"
		c.RuntimeParams = map[string]string{}
	}
	c.TLSConfig = transport.Clone()
	c.Fallbacks = nil
	return nil
}

func (p *Postgres) InstanceDeadline(ctx context.Context, id, boot string) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	instance, err := p.q.ReadInstance(ctx, id)
	if err != nil {
		return time.Time{}, storeError(err, ErrFenced)
	}
	if instance.BootID != boot || !time.Now().Before(instance.LeaseExpiresAt) {
		return time.Time{}, ErrFenced
	}
	return instance.LeaseExpiresAt, nil
}
