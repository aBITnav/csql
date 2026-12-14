package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"cloud.google.com/go/cloudsqlconn"
	"github.com/aBITnav/csql/internal/instance"
)

// DialFunc dials the remote Cloud SQL instance and returns a raw stream connection.
type DialFunc func(ctx context.Context) (net.Conn, error)

// Options configures the local mTLS/IAM TCP tunnel server.
type Options struct {
	ConnectionName instance.ConnectionName
	BindAddr       string          // defaults to "127.0.0.1"
	Port           int             // 0 = auto-select collision-free ephemeral port
	IPType         instance.IPType // auto, public, private, psc
	IAMAuth        bool
	LazyRefresh    bool
	DrainTimeout    time.Duration // defaults to 5s
	DialTimeout     time.Duration // defaults to 15s
	MaxPoolSize     int           // optional bounded connection pool semaphore (0 = unlimited)
	PoolWaitTimeout time.Duration // max wait for a pool slot when MaxPoolSize > 0 (defaults to 5s)
	HealthAddr      string        // optional HTTP /healthz & /readyz address (e.g. ":9090")
	Logger          *slog.Logger

	// DialOverride allows injecting a custom dialer in tests without contacting GCP.
	DialOverride DialFunc
}

// Stats captures live operational telemetry for the tunnel.
type Stats struct {
	ConnectionName    string `json:"connectionName"`
	ListenAddr        string `json:"listenAddr"`
	ActiveConnections int64  `json:"activeConnections"`
	TotalConnections  int64  `json:"totalConnections"`
	FailedDials       int64  `json:"failedDials"`
	PoolMaxSize       int    `json:"poolMaxSize,omitempty"`
	PoolWaiting       int64  `json:"poolWaiting,omitempty"`
	PoolRejected      int64  `json:"poolRejected,omitempty"`
	BytesIn           int64  `json:"bytesIn"`
	BytesOut          int64  `json:"bytesOut"`
	Ready             bool   `json:"ready"`
}

// Server is a production-grade, race-free local TCP proxy forwarding connections
// through an embedded Cloud SQL Go Connector dialer (mTLS 1.3 + optional IAM AuthN).
type Server struct {
	opts         Options
	logger       *slog.Logger
	listener     net.Listener
	dialer       *cloudsqlconn.Dialer
	dialFn       DialFunc
	healthServer *http.Server

	ready        atomic.Bool
	activeConns  atomic.Int64
	totalConns   atomic.Int64
	failedDials  atomic.Int64
	poolSem      chan struct{}
	poolWaiting  atomic.Int64
	poolRejected atomic.Int64
	bytesIn      atomic.Int64
	bytesOut     atomic.Int64

	cancel   context.CancelFunc
	wg       sync.WaitGroup
	closeMu  sync.Mutex
	closed   bool
}

// NewRoundRobinDialer wraps multiple replica DialFuncs into a round-robin load-balanced
// dialer that automatically fails over to the next healthy replica on dial error.
func NewRoundRobinDialer(dialers ...DialFunc) (DialFunc, error) {
	if len(dialers) == 0 {
		return nil, errors.New("at least one replica dialer is required")
	}
	var counter atomic.Uint64
	return func(ctx context.Context) (net.Conn, error) {
		n := uint64(len(dialers))
		start := counter.Add(1) - 1
		var errs []error
		for i := uint64(0); i < n; i++ {
			idx := (start + i) % n
			conn, err := dialers[idx](ctx)
			if err == nil {
				return conn, nil
			}
			errs = append(errs, fmt.Errorf("replica[%d]: %w", idx, err))
		}
		return nil, fmt.Errorf("all %d read replicas failed dial: %w", len(dialers), errors.Join(errs...))
	}, nil
}

// Start initializes the Cloud SQL connector dialer, binds the local TCP socket,
// optionally starts the HTTP health probe server, and begins accepting connections.
func Start(ctx context.Context, opts Options) (*Server, error) {
	if opts.BindAddr == "" {
		opts.BindAddr = "127.0.0.1"
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = 5 * time.Second
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = 15 * time.Second
	}
	if opts.PoolWaitTimeout <= 0 {
		opts.PoolWaitTimeout = 5 * time.Second
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	s := &Server{
		opts:   opts,
		logger: logger,
	}
	if opts.MaxPoolSize > 0 {
		s.poolSem = make(chan struct{}, opts.MaxPoolSize)
	}

	if opts.DialOverride != nil {
		s.dialFn = opts.DialOverride
	} else {
		var dialerOpts []cloudsqlconn.Option
		if opts.IAMAuth {
			dialerOpts = append(dialerOpts, cloudsqlconn.WithIAMAuthN())
		}
		if opts.LazyRefresh {
			dialerOpts = append(dialerOpts, cloudsqlconn.WithLazyRefresh())
		}
		d, err := cloudsqlconn.NewDialer(ctx, dialerOpts...)
		if err != nil {
			return nil, fmt.Errorf("initializing embedded Cloud SQL dialer: %w", err)
		}
		s.dialer = d

		var dialCallOpts []cloudsqlconn.DialOption
		switch opts.IPType {
		case instance.IPTypePublic:
			dialCallOpts = append(dialCallOpts, cloudsqlconn.WithPublicIP())
		case instance.IPTypePrivate:
			dialCallOpts = append(dialCallOpts, cloudsqlconn.WithPrivateIP())
		case instance.IPTypePSC:
			dialCallOpts = append(dialCallOpts, cloudsqlconn.WithPSC())
		}

		cnStr := opts.ConnectionName.String()
		s.dialFn = func(dialCtx context.Context) (net.Conn, error) {
			return d.Dial(dialCtx, cnStr, dialCallOpts...)
		}
	}

	addr := fmt.Sprintf("%s:%d", opts.BindAddr, opts.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if s.dialer != nil {
			_ = s.dialer.Close()
		}
		return nil, fmt.Errorf("binding local tunnel socket on %s: %w", addr, err)
	}
	s.listener = ln

	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel

	if opts.HealthAddr != "" {
		if err := s.startHealthServer(opts.HealthAddr); err != nil {
			_ = ln.Close()
			if s.dialer != nil {
				_ = s.dialer.Close()
			}
			cancel()
			return nil, err
		}
	}

	s.ready.Store(true)
	s.wg.Add(1)
	go s.acceptLoop(runCtx)

	s.logger.Info("cloud sql tunnel started",
		"instance", opts.ConnectionName.String(),
		"listen", s.Addr(),
		"iam_auth", opts.IAMAuth,
		"ip_type", string(opts.IPType),
	)

	return s, nil
}

// Addr returns the bound host:port string.
func (s *Server) Addr() string {
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Port returns the actual bound TCP port (useful when Options.Port == 0).
func (s *Server) Port() int {
	if s.listener == nil {
		return 0
	}
	if tcpAddr, ok := s.listener.Addr().(*net.TCPAddr); ok {
		return tcpAddr.Port
	}
	return 0
}

// Host returns the bound IP address.
func (s *Server) Host() string {
	if s.listener == nil {
		return ""
	}
	if tcpAddr, ok := s.listener.Addr().(*net.TCPAddr); ok {
		return tcpAddr.IP.String()
	}
	return s.opts.BindAddr
}

// Probe performs an immediate test dial to verify end-to-end Cloud SQL reachability & latency.
func (s *Server) Probe(ctx context.Context) (time.Duration, error) {
	dialCtx, cancel := context.WithTimeout(ctx, s.opts.DialTimeout)
	defer cancel()

	start := time.Now()
	conn, err := s.dialFn(dialCtx)
	if err != nil {
		return 0, err
	}
	_ = conn.Close()
	return time.Since(start), nil
}

// Stats returns a point-in-time snapshot of tunnel metrics.
func (s *Server) Stats() Stats {
	return Stats{
		ConnectionName:    s.opts.ConnectionName.String(),
		ListenAddr:        s.Addr(),
		ActiveConnections: s.activeConns.Load(),
		TotalConnections:  s.totalConns.Load(),
		FailedDials:       s.failedDials.Load(),
		PoolMaxSize:       s.opts.MaxPoolSize,
		PoolWaiting:       s.poolWaiting.Load(),
		PoolRejected:      s.poolRejected.Load(),
		BytesIn:           s.bytesIn.Load(),
		BytesOut:          s.bytesOut.Load(),
		Ready:             s.ready.Load(),
	}
}

// Close gracefully stops accepting new connections, drains active connections up to
// DrainTimeout, closes the health server, and releases the embedded Cloud SQL dialer.
func (s *Server) Close() error {
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	s.closeMu.Unlock()

	s.ready.Store(false)
	if s.cancel != nil {
		s.cancel()
	}

	var errs []error
	if s.listener != nil {
		if err := s.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}

	if s.healthServer != nil {
		hCtx, hCancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := s.healthServer.Shutdown(hCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
		hCancel()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(s.opts.DrainTimeout):
		s.logger.Warn("tunnel drain timeout reached with active connections", "active", s.activeConns.Load())
	}

	if s.dialer != nil {
		if err := s.dialer.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		clientConn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			s.logger.Warn("accept error", "error", err)
			continue
		}

		s.wg.Add(1)
		go s.handleConn(ctx, clientConn)
	}
}

func (s *Server) handleConn(ctx context.Context, clientConn net.Conn) {
	defer s.wg.Done()
	defer clientConn.Close()

	// Enforce bounded upstream connection pool cap if configured (--pool-size).
	if s.poolSem != nil {
		s.poolWaiting.Add(1)
		timer := time.NewTimer(s.opts.PoolWaitTimeout)
		select {
		case s.poolSem <- struct{}{}:
			timer.Stop()
			s.poolWaiting.Add(-1)
			defer func() { <-s.poolSem }()
		case <-timer.C:
			s.poolWaiting.Add(-1)
			s.poolRejected.Add(1)
			s.logger.Warn("connection rejected: pool wait timeout exceeded", "max_pool_size", s.opts.MaxPoolSize)
			return
		case <-ctx.Done():
			timer.Stop()
			s.poolWaiting.Add(-1)
			return
		}
	}

	s.totalConns.Add(1)
	s.activeConns.Add(1)
	defer s.activeConns.Add(-1)

	dialCtx, cancel := context.WithTimeout(ctx, s.opts.DialTimeout)
	remoteConn, err := s.dialFn(dialCtx)
	cancel()
	if err != nil {
		s.failedDials.Add(1)
		s.logger.Error("failed dialing Cloud SQL instance", "instance", s.opts.ConnectionName.String(), "error", err)
		return
	}
	defer remoteConn.Close()

	// Cancel blocked reads promptly when parent shutdown context ends.
	stopWatch := context.AfterFunc(ctx, func() {
		_ = clientConn.SetDeadline(time.Now())
		_ = remoteConn.SetDeadline(time.Now())
	})
	defer stopWatch()

	var copyWG sync.WaitGroup
	copyWG.Add(2)

	// Client -> Remote
	go func() {
		defer copyWG.Done()
		n, _ := io.Copy(remoteConn, clientConn)
		s.bytesIn.Add(n)
		closeWrite(remoteConn)
	}()

	// Remote -> Client
	go func() {
		defer copyWG.Done()
		n, _ := io.Copy(clientConn, remoteConn)
		s.bytesOut.Add(n)
		closeWrite(clientConn)
	}()

	copyWG.Wait()
}

func closeWrite(c net.Conn) {
	type halfCloser interface {
		CloseWrite() error
	}
	if hc, ok := c.(halfCloser); ok {
		_ = hc.CloseWrite()
	}
}

func (s *Server) startHealthServer(addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !s.ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "not_ready"})
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(s.Stats())
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(s.Stats())
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		st := s.Stats()
		readyVal := 0
		if st.Ready {
			readyVal = 1
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "# HELP csql_tunnel_ready Whether the Cloud SQL tunnel is ready (1 or 0).\n# TYPE csql_tunnel_ready gauge\ncsql_tunnel_ready{instance=%q} %d\n", st.ConnectionName, readyVal)
		fmt.Fprintf(w, "# HELP csql_tunnel_active_connections Currently open TCP connections.\n# TYPE csql_tunnel_active_connections gauge\ncsql_tunnel_active_connections{instance=%q} %d\n", st.ConnectionName, st.ActiveConnections)
		fmt.Fprintf(w, "# HELP csql_tunnel_connections_total Total accepted TCP connections.\n# TYPE csql_tunnel_connections_total counter\ncsql_tunnel_connections_total{instance=%q} %d\n", st.ConnectionName, st.TotalConnections)
		fmt.Fprintf(w, "# HELP csql_tunnel_dial_failures_total Total failed upstream Cloud SQL dials.\n# TYPE csql_tunnel_dial_failures_total counter\ncsql_tunnel_dial_failures_total{instance=%q} %d\n", st.ConnectionName, st.FailedDials)
		fmt.Fprintf(w, "# HELP csql_tunnel_bytes_in_total Total bytes forwarded from client to Cloud SQL.\n# TYPE csql_tunnel_bytes_in_total counter\ncsql_tunnel_bytes_in_total{instance=%q} %d\n", st.ConnectionName, st.BytesIn)
		fmt.Fprintf(w, "# HELP csql_tunnel_bytes_out_total Total bytes forwarded from client to Cloud SQL.\n# TYPE csql_tunnel_bytes_out_total counter\ncsql_tunnel_bytes_out_total{instance=%q} %d\n", st.ConnectionName, st.BytesOut)
		if st.PoolMaxSize > 0 {
			fmt.Fprintf(w, "# HELP csql_tunnel_pool_max_size Configured max upstream connection pool limit.\n# TYPE csql_tunnel_pool_max_size gauge\ncsql_tunnel_pool_max_size{instance=%q} %d\n", st.ConnectionName, st.PoolMaxSize)
			fmt.Fprintf(w, "# HELP csql_tunnel_pool_waiting Currently queued client connections awaiting a pool slot.\n# TYPE csql_tunnel_pool_waiting gauge\ncsql_tunnel_pool_waiting{instance=%q} %d\n", st.ConnectionName, st.PoolWaiting)
			fmt.Fprintf(w, "# HELP csql_tunnel_pool_rejected_total Connections rejected due to pool wait timeout.\n# TYPE csql_tunnel_pool_rejected_total counter\ncsql_tunnel_pool_rejected_total{instance=%q} %d\n", st.ConnectionName, st.PoolRejected)
		}
	})

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("binding health server on %s: %w", addr, err)
	}

	s.healthServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = s.healthServer.Serve(ln)
	}()
	return nil
}
