package cockroach

import (
	"context"
	gosql "database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cockroachdb/cockroach/pkg/base"
	"github.com/cockroachdb/cockroach/pkg/server"
	"github.com/cockroachdb/cockroach/pkg/testutils/serverutils"
	"github.com/cockroachdb/cockroach/pkg/util"
	_ "github.com/lib/pq"

	"github.com/lawRathod/GoDES/runner"
)

// The node's name: the runner labels every goroutine the server starts with it, and its simulated
// disk is mounted under it.
const nodeName = "n1"

func init() {
	// CockroachDB's own in-process server constructor. Registering it is what its package tests do
	// in TestMain; the factory is process-global, so it is set once here.
	serverutils.InitTestServerFactory(server.TestServerFactory)
	// An insecure test server listens on util.IsolatedTestAddr, a 127.a.b.c address drawn in
	// package init from the main goroutine's random stream. That stream's position at init
	// follows the host (it moves with wall time between processes of one seed), and the address
	// reaches the node status in the WAL, so fix it here before any server starts.
	util.IsolatedTestAddr = util.NewUnresolvedAddr("tcp", "127.0.0.1:0")
}

// System is one CockroachDB world: a single-node cluster and a SQL connection to it over the
// simulated network.
type System struct {
	cfg Config
	srv serverutils.TestServerInterface
	db  *gosql.DB

	offered  int
	acked    map[int]string
	errs     []string
	got      map[int]string
	readErr  string
	writeLat []time.Duration
	started  time.Time
	upMs     int64
}

// Build is the ONE way this world comes up: one node on its simulated disk, started on the node's
// goroutines, plus a SQL client in the harness.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()
	if cfg.pinErr != "" {
		return nil, errors.New(cfg.pinErr)
	}
	args := base.TestServerArgs{
		// Insecure: no certificates to load, and the SQL client speaks plain pgwire.
		Insecure: true,
		// Decide the two metamorphic test choices here, so neither is drawn from a host random
		// source: no virtual cluster in front of the system tenant, and gRPC between components.
		DefaultTestTenant: base.TestIsSpecificToStorageLayerAndNeedsASystemTenant,
		DefaultDRPCOption: base.TestDRPCDisabled,
	}
	if cfg.Store == "disk" {
		dir, err := e.Mount(nodeName)
		if err != nil {
			return nil, err
		}
		args.StoreSpecs = []base.StoreSpec{{Path: dir}}
	}
	s := &System{cfg: cfg, acked: map[int]string{}}
	start := time.Now()
	var err error
	e.Node(nodeName, func() {
		// The server's environment sampler writes Go heap profiles, memory-monitoring and stats
		// dumps under the store's logs directory. A heap profile holds the allocation samples of
		// the whole process, including the ones made before the bubble, so its size moved between
		// processes of one seed. An interval of 0 is CockroachDB's own switch for those profilers;
		// it is set in the node's environment, which is the one the server reads.
		if err = os.Setenv("COCKROACH_MEMPROF_INTERVAL", "0"); err != nil {
			return
		}
		s.srv, err = serverutils.StartServerOnlyE(t, args)
	})
	if err != nil {
		return nil, fmt.Errorf("cockroach: start: %w", err)
	}
	s.upMs = time.Since(start).Milliseconds()
	// A plain pgwire URL, not the test server's SQLConn: SQLConn writes client certificates to a
	// host temp directory even for an insecure server. The password is never checked by an insecure
	// server; giving one stops lib/pq from stat-ing ~/.pgpass on the host.
	url := fmt.Sprintf("postgresql://root:godes@%s/defaultdb?sslmode=disable", s.srv.ApplicationLayer().AdvSQLAddr())
	if s.db, err = gosql.Open("postgres", url); err != nil {
		s.srv.Stopper().Stop(context.Background())
		return nil, fmt.Errorf("cockroach: sql client: %w", err)
	}
	return s, nil
}

// Drive creates one table, writes cfg.Rows rows one INSERT at a time, then reads the table back.
func (s *System) Drive(t *testing.T) error {
	ctx := context.Background()
	s.started = time.Now()
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE kv (k INT PRIMARY KEY, v STRING NOT NULL)`); err != nil {
		return fmt.Errorf("cockroach: create table: %w", err)
	}
	for i := 0; i < s.cfg.Rows; i++ {
		v := fmt.Sprintf("v%d", i)
		s.offered++
		t0 := time.Now()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO kv (k, v) VALUES ($1, $2)`, i, v); err != nil {
			s.errs = append(s.errs, fmt.Sprintf("k=%d: %v", i, err))
			continue
		}
		s.writeLat = append(s.writeLat, time.Since(t0))
		s.acked[i] = v
	}
	time.Sleep(time.Duration(s.cfg.HoldMs) * time.Millisecond)
	rows, err := s.db.QueryContext(ctx, `SELECT k, v FROM kv`)
	if err != nil {
		s.readErr = err.Error()
		return nil
	}
	defer rows.Close()
	s.got = map[int]string{}
	for rows.Next() {
		var k int
		var v string
		if err := rows.Scan(&k, &v); err != nil {
			s.readErr = err.Error()
			return nil
		}
		s.got[k] = v
	}
	if err := rows.Err(); err != nil {
		s.readErr = err.Error()
	}
	return nil
}

// Checks are read while the node is still up.
func (s *System) Checks() []runner.Verdict {
	return []runner.Verdict{
		checkAckedRowsRead(s.acked, s.got, s.readErr),
		checkNoPhantomRows(s.offered, s.got, s.readErr),
	}
}

// Stop closes the client and the node's stopper, which waits for every task the server started.
func (s *System) Stop(t *testing.T) {
	if s.db != nil {
		_ = s.db.Close()
	}
	s.srv.Stopper().Stop(context.Background())
}

// Details is this bench's own measurement.
func (s *System) Details() any {
	var maxLat time.Duration
	for _, d := range s.writeLat {
		maxLat = max(maxLat, d)
	}
	return map[string]any{
		"startup_ms":   s.upMs,
		"offered":      s.offered,
		"acked":        len(s.acked),
		"read_back":    len(s.got),
		"write_errors": s.errs,
		"read_error":   s.readErr,
		"max_write_ms": maxLat.Milliseconds(),
	}
}

func (s *System) Describe() string {
	return fmt.Sprintf("%s acked=%d/%d up=%dms", s.cfg, len(s.acked), s.offered, s.upMs)
}
