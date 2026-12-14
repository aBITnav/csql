package tunnel

import (
	"context"
	"encoding/binary"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

func TestClassifySQLAndRWSessionRouter(t *testing.T) {
	r := NewRWSessionRouter(true)

	if got := r.Route("SELECT * FROM orders WHERE id = 1"); got != RouteReplica {
		t.Fatalf("plain SELECT should route to replica, got %s", got)
	}
	if got := r.Route("/* comment */ SELECT * FROM orders FOR UPDATE"); got != RoutePrimary {
		t.Fatalf("SELECT FOR UPDATE must route to primary, got %s", got)
	}
	if got := r.Route("WITH cte AS (SELECT id FROM users) SELECT * FROM cte"); got != RouteReplica {
		t.Fatalf("read-only CTE should route to replica, got %s", got)
	}
	if got := r.Route("WITH d AS (DELETE FROM tmp RETURNING id) SELECT * FROM d"); got != RoutePrimary {
		t.Fatalf("data-modifying CTE must route to primary, got %s", got)
	}

	// Explicit transaction pins subsequent SELECTs to primary until COMMIT
	if got := r.Route("BEGIN"); got != RoutePrimary || !r.InTransaction() {
		t.Fatalf("BEGIN should pin session to primary")
	}
	if got := r.Route("SELECT * FROM orders"); got != RoutePrimary {
		t.Fatalf("SELECT inside BEGIN tx must stay on primary, got %s", got)
	}
	if got := r.Route("COMMIT"); got != RoutePrimary || r.InTransaction() {
		t.Fatalf("COMMIT should unpin transaction")
	}
	if got := r.Route("SELECT 1"); got != RouteReplica {
		t.Fatalf("SELECT after COMMIT should route back to replica, got %s", got)
	}

	reads, writes := r.Counts()
	if reads != 3 || writes != 5 {
		t.Fatalf("expected reads=3 writes=5, got reads=%d writes=%d", reads, writes)
	}
}

func TestWireQueryExtractorsPGAndMySQL(t *testing.T) {
	// Postgres 'Q' Simple Query packet
	q := "SELECT 42;"
	pgPkt := make([]byte, 1+4+len(q)+1)
	pgPkt[0] = 'Q'
	binary.BigEndian.PutUint32(pgPkt[1:5], uint32(4+len(q)+1))
	copy(pgPkt[5:], q)
	if got, ok := ExtractPGWireQuery(pgPkt); !ok || got != q {
		t.Fatalf("ExtractPGWireQuery('Q') = (%q, %v), want %q", got, ok, q)
	}

	// Postgres 'P' Parse packet: stmtName="s1\0" + query="INSERT INTO t VALUES (1)\0" + paramCount(0)
	parsePayload := append([]byte("s1\x00INSERT INTO t VALUES (1)\x00"), 0, 0)
	pgParse := make([]byte, 1+4+len(parsePayload))
	pgParse[0] = 'P'
	binary.BigEndian.PutUint32(pgParse[1:5], uint32(4+len(parsePayload)))
	copy(pgParse[5:], parsePayload)
	if got, ok := ExtractPGWireQuery(pgParse); !ok || got != "INSERT INTO t VALUES (1)" {
		t.Fatalf("ExtractPGWireQuery('P') = (%q, %v)", got, ok)
	}

	// MySQL COM_QUERY packet
	mq := "SHOW STATUS"
	plen := 1 + len(mq)
	myPkt := make([]byte, 4+plen)
	myPkt[0] = byte(plen)
	myPkt[4] = 0x03
	copy(myPkt[5:], mq)
	if got, ok := ExtractMySQLWireQuery(myPkt); !ok || got != mq {
		t.Fatalf("ExtractMySQLWireQuery = (%q, %v), want %q", got, ok, mq)
	}
}

func TestTunnelBoundedConnectionPoolRejectsOverflow(t *testing.T) {
	cn, _ := instance.ParseConnectionName("acme-proj:us-central1:prod-pg")
	release := make(chan struct{})

	srv, err := Start(context.Background(), Options{
		ConnectionName:  cn,
		MaxPoolSize:     1,
		PoolWaitTimeout: 60 * time.Millisecond,
		DialOverride: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				<-release
				_ = c2.Close()
			}()
			return c1, nil
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close()

	// Occupy the single pool slot
	c1, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()

	// Wait briefly so slot 1 is acquired
	time.Sleep(25 * time.Millisecond)

	// Second connection should time out waiting for pool slot and increment PoolRejected
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c2, err := net.Dial("tcp", srv.Addr())
		if err == nil {
			buf := make([]byte, 1)
			_, _ = c2.Read(buf)
			_ = c2.Close()
		}
	}()
	wg.Wait()

	close(release)
	st := srv.Stats()
	if st.PoolMaxSize != 1 || st.PoolRejected < 1 {
		t.Fatalf("expected PoolMaxSize=1 and PoolRejected>=1, got %+v", st)
	}
}
