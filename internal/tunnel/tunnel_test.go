package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

func TestTunnelConcurrentStreamingAndHealthProbes(t *testing.T) {
	// Start a mock upstream TCP echo server simulating Cloud SQL backend.
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	go func() {
		for {
			c, err := backend.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// Pick an unused port for the health probe server.
	hLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	healthAddr := hLn.Addr().String()
	_ = hLn.Close()

	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	srv, err := Start(context.Background(), Options{
		ConnectionName: cn,
		Port:           0,
		HealthAddr:     healthAddr,
		DrainTimeout:   2 * time.Second,
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", backend.Addr().String())
		},
	})
	if err != nil {
		t.Fatalf("tunnel.Start failed: %v", err)
	}
	defer srv.Close()

	// Verify /healthz and /readyz HTTP probes.
	resp, err := http.Get("http://" + healthAddr + "/readyz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on /readyz, got err=%v resp=%v", err, resp)
	}
	var stats Stats
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		t.Fatalf("decoding /readyz JSON: %v", err)
	}
	resp.Body.Close()
	if !stats.Ready {
		t.Fatal("expected ready=true")
	}

	// Verify Probe() works.
	if _, err := srv.Probe(context.Background()); err != nil {
		t.Fatalf("Probe failed: %v", err)
	}

	// Blast 20 concurrent client connections with half-close semantics (race detector active!).
	const concurrency = 20
	var wg sync.WaitGroup
	errCh := make(chan error, concurrency)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", srv.Addr(), 2*time.Second)
			if err != nil {
				errCh <- err
				return
			}
			defer conn.Close()

			payload := []byte(fmt.Sprintf("SELECT %d -- payload %s", id, bytes.Repeat([]byte("A"), 2048)))
			if _, err := conn.Write(payload); err != nil {
				errCh <- err
				return
			}
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
			echoed, err := io.ReadAll(conn)
			if err != nil {
				errCh <- err
				return
			}
			if !bytes.Equal(echoed, payload) {
				errCh <- fmt.Errorf("client %d mismatch: got %d bytes, want %d", id, len(echoed), len(payload))
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	finalStats := srv.Stats()
	if finalStats.TotalConnections < concurrency {
		t.Fatalf("expected >=%d total connections, got %d", concurrency, finalStats.TotalConnections)
	}
	if finalStats.BytesIn == 0 || finalStats.BytesOut == 0 {
		t.Fatalf("expected non-zero byte counters: %+v", finalStats)
	}
}

func TestTunnelTracksFailedDials(t *testing.T) {
	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	srv, err := Start(context.Background(), Options{
		ConnectionName: cn,
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			return nil, errors.New("simulated VPC block")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := net.DialTimeout("tcp", srv.Addr(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(c)
	_ = c.Close()

	time.Sleep(30 * time.Millisecond)
	if srv.Stats().FailedDials < 1 {
		t.Fatalf("expected FailedDials >= 1, got %+v", srv.Stats())
	}
}

func TestPrometheusMetricsAndRoundRobinFailover(t *testing.T) {
	// Test Prometheus /metrics exposition format
	hLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	healthAddr := hLn.Addr().String()
	_ = hLn.Close()

	cn, _ := instance.ParseConnectionName("my-proj:us-central1:prod-pg")
	srv, err := Start(context.Background(), Options{
		ConnectionName: cn,
		HealthAddr:     healthAddr,
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	resp, err := http.Get("http://" + healthAddr + "/metrics")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on /metrics, got err=%v resp=%v", err, resp)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(body, []byte("csql_tunnel_ready{instance=\"my-proj:us-central1:prod-pg\"} 1")) {
		t.Fatalf("unexpected Prometheus metrics output:\n%s", string(body))
	}

	// Test NewRoundRobinDialer fails over cleanly when replica 0 is down
	var hits1, hits2 int
	rr, err := NewRoundRobinDialer(
		func(ctx context.Context) (net.Conn, error) {
			hits1++
			return nil, errors.New("replica-0 down")
		},
		func(ctx context.Context) (net.Conn, error) {
			hits2++
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		c, err := rr(context.Background())
		if err != nil {
			t.Fatalf("expected round-robin failover to succeed, got %v", err)
		}
		_ = c.Close()
	}
	if hits1 == 0 || hits2 != 4 {
		t.Fatalf("expected replica-1 to serve all 4 dials after failover (hits1=%d hits2=%d)", hits1, hits2)
	}
}
