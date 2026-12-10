package etcd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"

	"github.com/lawRathod/GoDES/bench/etcd/storm"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

// readyTimeoutMs bounds the wait for the node to become ready.
const readyTimeoutMs = 60_000

// System is one etcd world: the embedded node, a client pointed at it, and the run's record.
type System struct {
	cfg Config
	e   *embed.Etcd
	cli *clientv3.Client

	t          *testing.T
	runStart   time.Time
	ran        bool
	offered    int
	keys       []string
	putLatMs   []int64
	want       map[string]string
	got        map[string]string
	revisions  []int64
	samples    []Sample
	statusErrs []string
	alarms     []string
	alarmRead  bool

	stormReport     *storm.Report
	recoverySamples []runner.Sample
	marks           []string

	churn                   churnWorld
	churnArrival            []time.Duration
	churnFinal              map[string]int64
	churnAfter              map[string]int64
	churnLastErr            string
	churnCompactErr         string
	churnRev                int64
	churnFsyncs             uint64
	churnFirstRefusalWrites int64
	churnFirstRefusalAtMs   int64
	quota                   quotaWorld
	quotaSteps              []quotaStep
	quotaWriteOK            []string
	quotaPlaced             int
	quotaPayload            int
	quotaReadErr            error
	quotaRefusedErr         string
	quotaRefusedPresent     bool
	quotaRefusedRaft        bool

	lease               leaseWorld
	leaseStage          string
	leaseStageErr       string
	leaseAttachedBefore int
	leaseSurvived       int
	leaseFinalTTL       int64
	leasePresent        int
	leaseRenewals       int
	leaseKAErrs         int
	leaseLastTTL        int64
	leaseFsyncs         uint64
	leaseSamples        []leaseSample
	leaseKeys           []string

	metrics               metricsWorld
	metricsSamples        []metricSample
	metricsWrites         int
	metricsErrors         int
	metricsFirstRefusal   int64
	metricsAllocAtRefusal int64
	metricsInUseAtRefusal int64
	metricsScrapeErr      string
	metricsPostErr        error

	disk              diskWorld
	diskPhases        map[string]*phaseAgg
	diskFsyncs        uint64
	diskVirtualMs     int64
	diskRaft          uint64
	diskApplied       uint64
	diskDBSize        int64
	diskLag           int64
	diskDrainMs       int64
	diskFailed        int
	diskGhostChecked  int
	diskGhostPresent  int
	diskWinStart      int64
	diskWinEnd        int64
	diskFirstWriteAbs int64
	diskIONowStart    int64
	diskIONowEnd      int64
	diskScheduleN     int

	life *lifecycleState
	meta *metastableState

	expSamples []runner.Sample

	raftIndex        uint64
	raftAppliedIndex uint64
	dbSize           int64
	dbSizeInUse      int64
	statusRead       bool
	obs              *Observation
}

// Build is the ONE way this world comes up: an embedded node on its simulated disk with loopback
// listeners, waited for, plus a client.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()

	if cfg.pinErr != "" {
		// A pin this bench refused (unknown knob, bad value, or an illegal pair). It is a bring-up failure so
		// the run leaves a row naming the pin, instead of running a world nobody asked for.
		return nil, errors.New(cfg.pinErr)
	}
	embedCfg := embed.NewConfig()
	embedCfg.Name = fmt.Sprintf("etcd-bench-%d", e.Seed)
	// The data directory is the node's simulated disk: the node's goroutines (env.Node below)
	// write, fsync and stat its WAL and bbolt file on the mount, not on the host.
	dir, err := e.Mount("etcd")
	if err != nil {
		return nil, err
	}
	embedCfg.Dir = dir
	loopback := func(port string) []url.URL {
		return []url.URL{{Scheme: "http", Host: "127.0.0.1:" + port}}
	}
	embedCfg.ListenClientUrls = loopback("40000")
	embedCfg.AdvertiseClientUrls = loopback("40000")
	embedCfg.ListenPeerUrls = loopback("40003")
	embedCfg.AdvertisePeerUrls = loopback("40003")
	embedCfg.InitialCluster = embedCfg.InitialClusterFromName(embedCfg.Name)
	embedCfg.TickMs = uint(cfg.TickMs)
	embedCfg.ElectionMs = uint(cfg.ElectionMs)
	embedCfg.SnapshotCount = uint64(cfg.SnapshotCount)
	if cfg.QuotaBytes != 0 {
		embedCfg.QuotaBackendBytes = int64(cfg.QuotaBytes)
	}
	if cfg.MetricsAddr != "" {
		embedCfg.ListenMetricsUrls = []url.URL{{Scheme: "http", Host: cfg.MetricsAddr}}
	}
	if cfg.SnapshotCatchUpEntries != 0 {
		embedCfg.SnapshotCatchUpEntries = cfg.SnapshotCatchUpEntries
	}
	if cfg.AutoCompactRetention != "" {
		if cfg.AutoCompactMode != "" {
			embedCfg.AutoCompactionMode = cfg.AutoCompactMode
		}
		embedCfg.AutoCompactionRetention = cfg.AutoCompactRetention
	}
	// Debug on purpose: a bench that silences a system's logs silences its own diagnostics, and this
	// bench's failure modes were found in messages below the threshold first chosen.
	embedCfg.LogLevel = "debug"

	var node *embed.Etcd
	var startErr error
	e.Node("etcd", func() { node, startErr = embed.StartEtcd(embedCfg) })
	if startErr != nil {
		return nil, fmt.Errorf("etcd: StartEtcd: %w", startErr)
	}
	select {
	case <-node.Server.ReadyNotify():
	case <-time.After(readyTimeoutMs * time.Millisecond):
		node.Close()
		return nil, fmt.Errorf("etcd: the node never became ready within %dms", readyTimeoutMs)
	}

	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{"http://" + node.Clients[0].Addr().String()},
		DialTimeout: 10 * time.Second,
	})
	if err != nil {
		node.Close()
		return nil, fmt.Errorf("etcd: client: %w", err)
	}

	return &System{
		cfg:      cfg,
		e:        node,
		cli:      cli,
		runStart: time.Now(),
		want:     map[string]string{},
		got:      map[string]string{},
	}, nil
}

// endpoint is the address the client is talking to, for the node's own status reads.
func (s *System) endpoint() string { return s.e.Clients[0].Addr().String() }

// Offer is the ONE way this system is asked to do something: write one key.
func (s *System) Offer(ctx context.Context, i int) error {
	key := fmt.Sprintf("k%04d", i)
	value := strings.Repeat("v", s.cfg.ValueBytes)
	started := time.Now() // virtual: the run is in a bubble
	resp, err := s.cli.Put(ctx, key, value)
	s.putLatMs = append(s.putLatMs, time.Since(started).Milliseconds())
	if err != nil {
		return fmt.Errorf("etcd: put %s: %w", key, err)
	}
	s.keys = append(s.keys, key)
	s.want[key] = value
	// The revision the node itself assigned, which is the node's own statement about where the write
	// landed. A monotone sequence of these is what makes a lost or replayed write visible.
	s.revisions = append(s.revisions, resp.Header.Revision)
	return nil
}

// Drive writes the run's keys, samples the node's own view as it goes, and reads everything back.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()

	var pace *time.Ticker
	if s.cfg.EveryMs > 0 {
		pace = time.NewTicker(time.Duration(s.cfg.EveryMs) * time.Millisecond)
		defer pace.Stop()
	}
	for i := 0; i < s.cfg.Puts; i++ {
		if i > 0 && pace != nil {
			<-pace.C
		}
		if err := s.Offer(ctx, i); err != nil {
			return err
		}
		s.offered++
		s.sample(ctx)
	}

	// Read every key back. This is the end-to-end observation: what the node's own store returns, not
	// a count the bench kept.
	for _, key := range s.keys {
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		resp, err := s.cli.Get(readCtx, key)
		cancel()
		if err != nil {
			s.statusErrs = append(s.statusErrs, fmt.Sprintf("get %s: %v", key, err))
			continue
		}
		if len(resp.Kvs) == 1 {
			s.got[key] = string(resp.Kvs[0].Value)
		}
	}
	s.sample(ctx)
	s.readAlarms(ctx)
	s.obs = s.assemble()
	s.ran = true
	return nil
}

// readAlarms records the node's own alarm list.
func (s *System) readAlarms(ctx context.Context) {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.cli.AlarmList(readCtx)
	if err != nil {
		s.statusErrs = append(s.statusErrs, fmt.Sprintf("alarms: %v", err))
		return
	}
	s.alarmRead = true
	for _, a := range resp.Alarms {
		s.alarms = append(s.alarms, a.Alarm.String())
	}
}

// sample records the node's own view: who it thinks leads, where its raft log is, and how much of it
// is applied. Read from the node's status endpoint, which is the system's statement about itself.
func (s *System) sample(ctx context.Context) {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.cli.Status(readCtx, s.endpoint())
	if err != nil {
		s.statusErrs = append(s.statusErrs, fmt.Sprintf("status: %v", err))
		return
	}
	s.samples = append(s.samples, Sample{
		AtMs:             time.Since(s.runStart).Milliseconds(),
		Leader:           resp.Leader,
		Term:             resp.RaftTerm,
		Revision:         resp.Header.Revision,
		RaftIndex:        resp.RaftIndex,
		RaftAppliedIndex: resp.RaftAppliedIndex,
	})
	s.raftIndex = resp.RaftIndex
	s.raftAppliedIndex = resp.RaftAppliedIndex
	s.dbSize = resp.DbSize
	s.dbSizeInUse = resp.DbSizeInUse
	s.statusRead = true
}

// assemble freezes the run's record at the measurement point, before teardown.
func (s *System) assemble() *Observation {
	var missing []string
	for _, key := range s.keys {
		if _, ok := s.got[key]; !ok {
			missing = append(missing, key)
		}
	}
	return &Observation{
		Keys:             append([]string(nil), s.keys...),
		Want:             s.want,
		Got:              s.got,
		Missing:          missing,
		Revisions:        append([]int64(nil), s.revisions...),
		Samples:          append([]Sample(nil), s.samples...),
		PutLatMs:         append([]int64(nil), s.putLatMs...),
		StatusErrs:       append([]string(nil), s.statusErrs...),
		Alarms:           append([]string(nil), s.alarms...),
		AlarmRead:        s.alarmRead,
		Offered:          s.offered,
		Declared:         s.cfg.Puts,
		RaftIndex:        s.raftIndex,
		RaftAppliedIndex: s.raftAppliedIndex,
		DbSize:           s.dbSize,
		DbSizeInUse:      s.dbSizeInUse,
		StatusRead:       s.statusRead,
	}
}

func (s *System) RegimeSamples() []runner.Sample {
	if s.obs == nil {
		return nil
	}
	out := make([]runner.Sample, 0, len(s.obs.Samples))
	for _, smp := range s.obs.Samples {
		hasLeader := 0.0
		if smp.Leader != 0 {
			hasLeader = 1
		}
		out = append(out, runner.Sample{AtMs: smp.AtMs, Values: map[string]float64{
			"has_leader": hasLeader,
			"term":       float64(smp.Term),
			"apply_lag":  float64(smp.RaftIndex) - float64(smp.RaftAppliedIndex),
		}})
	}
	return out
}

// Monitor is the node's OWN regime verdict: what etcd's alarm store says about itself at the end of the run, in the system's words rather than the bench's.
func (s *System) Monitor() string {
	if s.obs == nil || !s.obs.AlarmRead {
		return "alarms=unread"
	}
	if len(s.obs.Alarms) == 0 {
		return "alarms=none"
	}
	return "alarms=" + strings.Join(s.obs.Alarms, ",")
}

func (s *System) logf(format string, args ...any) {
	if s.t != nil {
		s.t.Logf(format, args...)
	}
}

func (s *System) recordSample(atMs int64, values map[string]float64) {
	s.expSamples = append(s.expSamples, runner.Sample{AtMs: atMs, Values: values})
}

func (s *System) samplePhase(name string, alloc, inUse int64, alarm bool, attempts int) {
	a := 0.0
	if alarm {
		a = 1
	}
	s.recoverySamples = append(s.recoverySamples, runner.Sample{
		AtMs: int64(len(s.recoverySamples) * 250), // one sample per phase; 250 ms apart so the series orders
		Values: map[string]float64{
			"alloc_bytes":  float64(alloc),
			"in_use_bytes": float64(inUse),
			"alarm":        a,
			"attempts":     float64(attempts),
		},
	})
}

func (s *System) recoveryReport() map[string]any {
	if s.stormReport == nil {
		return map[string]any{"storm": "did not run", "marks": s.marks}
	}
	r := *s.stormReport
	peak, at := r.Peak()
	return map[string]any{
		"retry":             string(r.Config.Policy),
		"hold_ms":           r.HoldMs,
		"hold_attempts":     r.HoldAttempts,
		"hold_ok":           r.HoldOK,
		"hold_alloc_first":  r.HoldAllocFirst,
		"hold_alloc_last":   r.HoldAllocLast,
		"hold_alarms_first": r.HoldAlarmFirst,
		"hold_alarms_last":  r.HoldAlarmLast,
		"hold_self_healed":  r.SelfHealed,
		"hold_raft_first":   r.HoldRaftFirst,
		"hold_raft_last":    r.HoldRaftLast,
		"hold_raft_delta":   r.HoldRaftDelta,
		"workers":           r.Config.Workers,
		"queue":             r.Config.Queue,
		"fill_placed":       r.Filled,
		"fill_err":          r.FillErr,
		"alloc_before":      r.Recovery.AllocBefore,
		"in_use_before":     r.Recovery.InUseBefore,
		"alloc_after":       r.Recovery.AllocAfter,
		"in_use_after":      r.Recovery.InUseAfter,
		"attempts":          len(r.Lats),
		"ok":                r.OK,
		"dropped":           r.Dropped,
		"failed":            r.Failed,
		"retries":           r.Retries,
		"p50_ms":            r.Percentile(50),
		"p99_ms":            r.Percentile(99),
		"peak_rps":          peak,
		"peak_at_ms":        at,
		"alarm_re_raised":   r.AlarmReRaised,
		"re_raised_at_ms":   r.ReRaisedAtMs,
		"marks":             s.marks,
		"buckets":           r.Buckets,
	}
}

// Describe names the world this seed drew, and — once the run has happened — what it did.
func (s *System) Describe() string {
	out := s.cfg.String()
	if !s.ran || s.obs == nil {
		return out
	}
	return fmt.Sprintf("%s offered=%d written=%d read_back=%d raft_index=%d raft_applied=%d status_reads=%d wall_ms=%d",
		out, s.obs.Offered, len(s.obs.Keys), len(s.obs.Got), s.obs.RaftIndex, s.obs.RaftAppliedIndex,
		len(s.obs.Samples), time.Since(s.runStart).Milliseconds())
}

// Stop tears the world down explicitly: the client, then the node, which releases its directory.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	if s.cli != nil {
		if err := s.cli.Close(); err != nil {
			t.Logf("etcd: client close: %v", err)
		}
	}
	if s.e != nil {
		s.e.Close()
	}
}

// percentile returns the nearest-rank percentile of xs (no interpolation: these are already quantised to
// milliseconds by the clock, and inventing a fraction would be a precision the measurement does not have).
func percentile(xs []int64, p int) int64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]int64(nil), xs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := (len(sorted)*p + 99) / 100 // nearest rank, 1-based
	if idx < 1 {
		idx = 1
	}
	return sorted[idx-1]
}

// Summary is what only this bench can read: its own counts.
func (s *System) Summary() map[string]any {
	out := map[string]any{
		// The disk model's own attribution: what it charged, by file and by class.
		"disk_by_file": DiskByFileReport(),
		"offered":      s.offered,
		// The run's own duration in VIRTUAL ms: a measurement of the system, not of the harness
		// (the harness's cost is the runner's wall_ms), and a cost table has to keep them apart.
		"virtual_ms":  time.Since(s.runStart).Milliseconds(),
		"written":     len(s.keys),
		"read":        len(s.got),
		"statuses":    len(s.samples),
		"read_errors": len(s.statusErrs),
	}
	if s.obs != nil && s.obs.AlarmRead {
		out["alarms"] = len(s.obs.Alarms)
	}
	if s.obs != nil {
		out["raft_index"] = s.obs.RaftIndex
		out["raft_applied"] = s.obs.RaftAppliedIndex
		if n := rtseam.SeamIORead(); n > 0 {
			out["fsyncs"] = n
			if s.offered > 0 {
				out["fsyncs_per_write"] = float64(n) / float64(s.offered)
			}
		}
		out["db_size"] = s.obs.DbSize
		out["db_in_use"] = s.obs.DbSizeInUse
		out["put_p50_ms"] = percentile(s.obs.PutLatMs, 50)
		out["put_p90_ms"] = percentile(s.obs.PutLatMs, 90)
		out["put_max_ms"] = percentile(s.obs.PutLatMs, 100)
		out["missing"] = len(s.obs.Missing)
	}
	return out
}
