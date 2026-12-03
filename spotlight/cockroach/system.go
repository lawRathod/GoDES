package cockroach

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/cockroach/pkg/base"
	"github.com/cockroachdb/cockroach/pkg/testutils/testcluster"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// nodes is the cluster size. Three, because the default zone config replicates three ways and
// WaitForFullReplication is what bring-up means here: a smaller cluster could never satisfy it.
const nodes = 3

// System is one cluster: the nodes, and the run's record of what was written and read back.
type System struct {
	cfg      Config
	tc       *testcluster.TestCluster
	order    []string
	want     map[string]string
	putErrs  []string
	obs      *Observation
	runStart time.Time
	ran      bool
	samples  []runner.Sample
	// writesDoneMs is when the last write returned, on the same clock the samples carry: the end of this
	// bench's own episode. See PushWindow.
	writesDoneMs int64
}

// Build is the ONE way this world comes up: a three-node cluster, then full replication.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()

	serverArgs := base.TestServerArgs{
		Insecure: true, // no certs to generate
		// No injected virtual cluster: this bench drives the storage layer directly, and a test tenant
		// would add an external process to every run.
		DefaultTestTenant: base.TestIsSpecificToStorageLayerAndNeedsASystemTenant,
		StoreSpecs:        []base.StoreSpec{{InMemory: true}},
	}
	clusterArgs := base.TestClusterArgs{ReplicationMode: base.ReplicationAuto, ServerArgs: serverArgs}
	if cfg.StoreOnDisk {
		clusterArgs.ServerArgsPerNode = make(map[int]base.TestServerArgs, nodes)
		for i := 0; i < nodes; i++ {
			perNode := serverArgs
			perNode.StoreSpecs = []base.StoreSpec{{Path: t.TempDir()}}
			clusterArgs.ServerArgsPerNode[i] = perNode
		}
	}
	tc := testcluster.StartTestCluster(t, nodes, clusterArgs)

	// Every range replicated according to the production zone config. A cluster that cannot get there
	// did not come up, and the failure is returned rather than waited on.
	if err := tc.WaitForFullReplication(); err != nil {
		tc.Stopper().Stop(context.Background())
		return nil, fmt.Errorf("cockroach: waiting for full replication: %w", err)
	}
	return &System{cfg: cfg, tc: tc, want: map[string]string{}, runStart: time.Now()}, nil
}

// Offer is the ONE way this system is asked to do something: write one key through node 0.
func (s *System) Offer(ctx context.Context, i int) error {
	key := fmt.Sprintf("k%04d", i)
	value := strings.Repeat("v", s.cfg.ValueBytes)
	if err := s.tc.Server(0).DB().Put(ctx, key, value); err != nil {
		s.putErrs = append(s.putErrs, fmt.Sprintf("%s: %v", key, err))
		return nil // recorded as evidence, not returned as a harness failure
	}
	s.order = append(s.order, key)
	s.want[key] = value
	return nil
}

// Drive writes the run's keys and then reads every one of them back through EVERY node's own client.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()

	var pace *time.Ticker
	if s.cfg.EveryMs > 0 {
		pace = time.NewTicker(time.Duration(s.cfg.EveryMs) * time.Millisecond)
		defer pace.Stop()
	}
	for i := 0; i < s.cfg.Keys; i++ {
		if i > 0 && pace != nil {
			<-pace.C
		}
		if err := s.Offer(ctx, i); err != nil {
			return err
		}
	}
	// A refused write is recorded as evidence rather than returned, so the point after the last ATTEMPT is
	// where the episode ends, on the workload clock the samples carry.
	s.writesDoneMs = time.Since(s.runStart).Milliseconds()

	read := make(map[int]map[string]string, s.tc.NumServers())
	readErr := make(map[int]map[string]string, s.tc.NumServers())
	for i := 0; i < s.tc.NumServers(); i++ {
		read[i] = map[string]string{}
		readErr[i] = map[string]string{}
		for _, key := range s.order {
			res, err := s.tc.Server(i).DB().Get(ctx, key)
			switch {
			case err != nil:
				readErr[i][key] = err.Error()
			case !res.Exists():
				readErr[i][key] = "missing"
			default:
				read[i][key] = string(res.ValueBytes())
			}
		}
		// The regime sample for this node, taken here because this is the instant the run already reaches:
		// node i's pass is over, so both levels exist and neither needs a read of its own.
		s.samples = append(s.samples, runner.Sample{
			AtMs:   time.Since(s.runStart).Milliseconds(),
			Values: nodeLevels(read, readErr, i, s.order),
		})
	}
	s.obs = &Observation{
		Order:    append([]string(nil), s.order...),
		Want:     s.want,
		Read:     read,
		ReadErr:  readErr,
		PutErrs:  append([]string(nil), s.putErrs...),
		Declared: s.cfg.Keys,
		Nodes:    s.tc.NumServers(),
	}
	s.ran = true
	return nil
}

// nodeLevels is one node's regime sample at the end of its read pass, as the two levels this record has.
func nodeLevels(read, readErr map[int]map[string]string, i int, keys []string) map[string]float64 {
	matching := 0
	for _, key := range keys {
		got, ok := read[i][key]
		if !ok {
			continue
		}
		if ref, refOK := read[0][key]; refOK && got == ref {
			matching++
		}
	}
	return map[string]float64{
		"answered": float64(len(keys) - len(readErr[i])),
		"matching": float64(matching),
	}
}

// RegimeSamples is the series the runner's regime channel reads: one instant per node's read pass, as the two LEVELS this record actually has.
func (s *System) RegimeSamples() []runner.Sample {
	return append([]runner.Sample(nil), s.samples...)
}

// PushWindow names this bench's own episode: the write burst.
func (s *System) PushWindow() runner.RegimeWindow {
	return runner.RegimeWindow{StartMs: 0, EndMs: s.writesDoneMs}
}

// Describe names the world this seed drew, and — once the run has happened — what it did.
func (s *System) Describe() string {
	out := s.cfg.String() + " realtime=true"
	if !s.ran || s.obs == nil {
		return out
	}
	agree := 0
	for _, key := range s.obs.Order {
		if s.obs.agreed(key) {
			agree++
		}
	}
	return fmt.Sprintf("%s written=%d read_agree=%d/%d put_errs=%d read_errs=%d wall_ms=%d",
		out, len(s.obs.Order), agree, len(s.obs.Order), len(s.obs.PutErrs), s.obs.readErrorCount(),
		time.Since(s.runStart).Milliseconds())
}

// Stop tears the cluster down explicitly, after the checks and before the settle.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	if s.tc != nil {
		s.tc.Stopper().Stop(context.Background())
	}
}

// Summary is what only this bench can read: its own counts and the cluster's agreement.
func (s *System) Summary() map[string]any {
	if s.obs == nil {
		return map[string]any{"keys": len(s.order)}
	}
	agree := 0
	for _, key := range s.obs.Order {
		if s.obs.agreed(key) {
			agree++
		}
	}
	return map[string]any{
		"written": len(s.obs.Order),
		// The run's own duration in VIRTUAL ms: a measurement of the system, not of the harness
		// (the harness's cost is the runner's wall_ms), and a cost table has to keep them apart.
		"virtual_ms":  time.Since(s.runStart).Milliseconds(),
		"nodes":       s.obs.Nodes,
		"agreeing":    agree,
		"put_errors":  len(s.obs.PutErrs),
		"read_errors": s.obs.readErrorCount(),
	}
}
