package etcd

import (
	"context"
	"fmt"
	"github.com/lawRathod/GoDES/net/seam"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestLifecycle(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "lifecycle-bench" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=lifecycle-bench (B1: one continuous run through the whole episode)")
	}
	w := lifecycleWorldFromEnv()
	quota, queue, holdMs, releaseMs := w.QuotaBytes, w.Queue, w.HoldMs, w.ReleaseMs
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: "lifecycle",
		Seeds:  []int64{1},
		Budget: 10 * time.Minute,
		// The episode is the system's own limit (a quota), not an armed fault, so nothing is declared here.
		RequiresNet: true,
		FileCost:    lifecycleCostFromEnv(),
		Horizon:     core.SimTime(holdMs + releaseMs + 30_000),
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.life = &lifecycleState{runDir: e.RunDir, quota: quota, holdMs: holdMs, releaseMs: releaseMs, queue: queue,
				workers: envInt("DST_WORKERS", 8)}
			return s, nil
		},
		World:   func(seed int64) any { return w },
		Details: func(s *System) any { return s.lifecycleReport() },
		Drive:   func(rt *testing.T, s *System) error { return s.DriveLifecycle() },
		Checks:  func(s *System) []runner.Verdict { return s.LifecycleChecks() },
		Stop:    func(rt *testing.T, s *System) { s.Stop(rt) },
		// The release's SHAPE is part of the identity: a paced single writer and an 8-worker sync retry are
		// different cells (they re-latch at different instants, per L10), so they must not share a fingerprint.
		Envelope: func(s *System) string {
			return s.cfg.String() + " " + w.String() + fmt.Sprintf(" release=w%d-sync10ms", s.life.workers)
		},
		Monitor: func(s *System) string { return s.Monitor() },
		Samples: func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"db_size":    "bytes",
			"db_in_use":  "bytes",
			"alarm":      "0/1",
			"raft_index": "count",
			"accepted":   "count",
			"refused":    "count",
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"quota_bytes": quota, "hold": holdMs, "release": releaseMs, "sample": 100}
		},
	})
}

func (s *System) DriveLifecycle() error {
	ctx := context.Background()
	val := strings.Repeat("v", s.cfg.ValueBytes)
	l := s.life
	phase := atomic.Value{}
	phase.Store("fill")
	phaseNow := func() string { return phase.Load().(string) }
	at := func() int64 { return int64(time.Since(s.runStart).Milliseconds()) }

	// The sampler: one goroutine on the virtual clock, 100 ms cadence, stopped before the drive returns (a
	// goroutine parked past the run panics the bubble).
	stopSampler := make(chan struct{})
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopSampler:
				return
			case <-tick.C:
				smp := lifeSample{AtMs: at(), Phase: phaseNow(), Accepted: l.accepted.Load(), Refused: l.refused.Load()}
				if st, err := s.cli.Status(ctx, s.endpoint()); err == nil {
					smp.DBSize, smp.DBInUse, smp.RaftIndex = st.DbSize, st.DbSizeInUse, st.RaftIndex
				}
				if list, ok := alarmsOK(ctx, s.cli); ok {
					smp.Alarm = len(list) > 0
				}
				l.samples = append(l.samples, smp)
				s.recordSample(smp.AtMs, map[string]float64{
					"db_size":    float64(smp.DBSize),
					"db_in_use":  float64(smp.DBInUse),
					"alarm":      boolF(smp.Alarm),
					"raft_index": float64(smp.RaftIndex),
					"accepted":   float64(smp.Accepted),
					"refused":    float64(smp.Refused),
				})
			}
		}
	}()
	defer func() { close(stopSampler); <-samplerDone }()

	put := func(key string) (bool, string) {
		_, err := s.cli.Put(ctx, key, val)
		if err != nil {
			l.refused.Add(1)
			return false, err.Error()
		}
		l.accepted.Add(1)
		return true, ""
	}

	// ---- 1. fill to refusal ---------------------------------------------------------------------------
	placed := 0
	for i := 0; i < 40000; i++ {
		ok, _ := put(fmt.Sprintf("fill%06d", i))
		if !ok {
			break
		}
		placed++
	}
	l.steps = append(l.steps, s.lifeStepAt(ctx, "fill: first refusal"))

	// ---- 2. hold: a live workload against the read-only member ----------------------------------------
	phase.Store("hold")
	holdEnd := time.Now().Add(time.Duration(l.holdMs) * time.Millisecond)
	for time.Now().Before(holdEnd) {
		put(fmt.Sprintf("hold%06d", int(at())))
		time.Sleep(20 * time.Millisecond) // virtual: ~50 writes/s, one client, as in the recovery cell
	}
	l.steps = append(l.steps, s.lifeStepAt(ctx, "hold: end"))

	// ---- 3. the operator's sequence, one step at a time ------------------------------------------------
	phase.Store("recover")
	if _, err := s.cli.Delete(ctx, "fill", clientv3.WithPrefix()); err != nil {
		s.logf("delete: %v", err)
	}
	l.steps = append(l.steps, s.lifeStepAt(ctx, "delete"))
	if st, err := s.cli.Status(ctx, s.endpoint()); err == nil {
		if _, err := s.cli.Compact(ctx, st.Header.Revision); err != nil {
			s.logf("compact: %v", err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	l.steps = append(l.steps, s.lifeStepAt(ctx, "compact"))
	if _, err := s.cli.Defragment(ctx, s.endpoint()); err != nil {
		s.logf("defrag: %v", err)
	}
	l.steps = append(l.steps, s.lifeStepAt(ctx, "defrag"))
	// The first wheel's probe: the file is small, the alarm is still up, so the write MUST still be refused.
	l.probeAfterDefrag = s.lifeProbe(ctx, "probe: after defrag (alarm still up)")
	s.disarmAll(ctx)
	l.steps = append(l.steps, s.lifeStepAt(ctx, "disarm"))
	// The second wheel's probe: now it must be accepted.
	l.probeAfterDisarm = s.lifeProbe(ctx, "probe: after disarm")

	phase.Store("release")
	releaseStart := at()
	releaseEnd := time.Now().Add(time.Duration(l.releaseMs) * time.Millisecond)
	type task struct{ key string }
	jobs := make(chan task, l.queue)
	for i := 0; i < l.queue; i++ {
		jobs <- task{key: fmt.Sprintf("app%06d", i)}
	}
	close(jobs)
	var wg sync.WaitGroup
	var alarmOnce sync.Once
	for w := 0; w < l.workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if time.Now().After(releaseEnd) {
					return
				}
				for {
					_, err := s.cli.Put(ctx, t.key, val)
					if err == nil {
						l.accepted.Add(1)
						break
					}
					l.refused.Add(1)
					alarmOnce.Do(func() {
						if list, ok := alarmsOK(ctx, s.cli); ok && len(list) > 0 {
							l.relatchAtMs = at() - releaseStart
						}
					})
					if time.Now().After(releaseEnd) {
						return
					}
					time.Sleep(10 * time.Millisecond) // virtual: the sync arm's fixed retry
				}
			}
		}()
	}
	wg.Wait()
	if l.relatchAtMs == 0 {
		if list, ok := alarmsOK(ctx, s.cli); ok && len(list) > 0 {
			l.relatchAtMs = at() - releaseStart
		} else {
			l.relatchAtMs = -1
		}
	}
	l.steps = append(l.steps, s.lifeStepAt(ctx, "release: end"))

	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(ctx)
	s.ran = true
	s.obs = s.assemble()
	s.writeLifecycleCSV()
	return nil
}

// lifeStepAt reads the node's state for a step, so the operator sequence is recorded as evidence rather than as
// the script's intentions.
func (s *System) lifeStepAt(ctx context.Context, name string) lifeStep {
	st := lifeStep{Name: name, AtMs: int64(time.Since(s.runStart).Milliseconds())}
	if r, err := s.cli.Status(ctx, s.endpoint()); err == nil {
		st.DBSize, st.InUse = r.DbSize, r.DbSizeInUse
	}
	if list, ok := alarmsOK(ctx, s.cli); ok {
		st.Alarms = strings.Join(list, ",")
	} else {
		st.Alarms = "unreadable"
	}
	return st
}

func (s *System) lifeProbe(ctx context.Context, name string) lifeStep {
	st := s.lifeStepAt(ctx, name)
	_, err := s.cli.Put(ctx, "probe-"+strings.ReplaceAll(name, " ", "-"), strings.Repeat("v", s.cfg.ValueBytes))
	st.OK, st.Err = err == nil, errString(err)
	if st.OK {
		s.life.accepted.Add(1)
	} else {
		s.life.refused.Add(1)
	}
	return st
}

func (s *System) disarmAll(ctx context.Context) {
	if list, err := s.cli.AlarmList(ctx); err == nil {
		for _, a := range list.Alarms {
			if _, derr := s.cli.AlarmDisarm(ctx, (*clientv3.AlarmMember)(a)); derr != nil {
				s.logf("disarm: %v", derr)
			}
		}
	}
}

// alarmsOK reads the alarm list and says whether the READ succeeded: an unreadable list is not an alarm.
func alarmsOK(ctx context.Context, cli *clientv3.Client) ([]string, bool) {
	list, err := cli.AlarmList(ctx)
	if err != nil {
		return nil, false
	}
	var out []string
	for _, a := range list.Alarms {
		out = append(out, a.Alarm.String())
	}
	return out, true
}

func boolF(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// writeLifecycleCSV emits the figure's data beside the row: one line per 100 ms sample, with the per-250 ms
// accepted/refused buckets derived from the cumulative counters (so a reader can rebucket without re-running).
func (s *System) writeLifecycleCSV() {
	l := s.life
	if l.runDir == "" {
		return
	}
	path := filepath.Join(l.runDir, "lifecycle.csv")
	f, err := os.Create(path)
	if err != nil {
		s.logf("lifecycle.csv: %v", err)
		return
	}
	defer f.Close()
	fmt.Fprintln(f, "at_ms,phase,db_size,db_in_use,alarm,raft_index,accepted,refused,accepted_in_bucket_250ms,refused_in_bucket_250ms")
	var lastAccepted, lastRefused, bucketStart int64 = 0, 0, 0
	for _, smp := range l.samples {
		if smp.AtMs-bucketStart >= 250 || bucketStart == 0 {
			// bucket boundary: rebase the deltas
			lastAccepted, lastRefused, bucketStart = smp.Accepted, smp.Refused, smp.AtMs
		}
		fmt.Fprintf(f, "%d,%s,%d,%d,%t,%d,%d,%d,%d,%d\n", smp.AtMs, smp.Phase, smp.DBSize, smp.DBInUse,
			smp.Alarm, smp.RaftIndex, smp.Accepted, smp.Refused, smp.Accepted-lastAccepted, smp.Refused-lastRefused)
	}
	s.life.csvPath = path
}

func (s *System) lifecycleReport() map[string]any {
	l := s.life
	if l == nil {
		return nil
	}
	fillRefusal := int64(-1)
	for _, st := range l.steps {
		if st.Name == "fill: first refusal" {
			fillRefusal = st.AtMs
		}
	}
	return map[string]any{
		"samples":            len(l.samples),
		"csv":                l.csvPath,
		"hold_ms":            l.holdMs,
		"release_ms":         l.releaseMs,
		"queue":              l.queue,
		"fill_refusal_at_ms": fillRefusal,
		"relatch_at_ms":      l.relatchAtMs,
		"accepted":           l.accepted.Load(),
		"refused":            l.refused.Load(),
		"steps":              l.steps,
		"probe_after_defrag": l.probeAfterDefrag,
		"probe_after_disarm": l.probeAfterDisarm,
		"alarms":             s.Monitor(),
	}
}

// LifecycleChecks are the two things the figure would otherwise assert without evidence.
func (s *System) LifecycleChecks() []runner.Verdict {
	l := s.life
	if l == nil || len(l.steps) == 0 {
		return []runner.Verdict{{Name: "relatch_lands_at_500ms", State: runner.Na, Detail: "the lifecycle never ran"}}
	}
	out := []runner.Verdict{}
	// 1. the re-latch, at a 2 MiB quota, is a 500 ms event (L6). A figure that showed otherwise would
	// contradict §5, so the cell refuses rather than publishing it.
	if l.quota != 2<<20 {
		out = append(out, runner.Verdict{Name: "relatch_lands_at_500ms", State: runner.Na,
			Detail: "window defined for the 2 MiB quota only"})
	} else {
		switch {
		case l.relatchAtMs < 0:
			out = append(out, runner.Verdict{Name: "relatch_lands_at_500ms", State: runner.Fail,
				Detail: "the release never re-raised NOSPACE: the episode the figure is meant to show did not happen"})
		case l.relatchAtMs >= 250 && l.relatchAtMs <= 1000:
			out = append(out, runner.Verdict{Name: "relatch_lands_at_500ms", State: runner.Pass,
				Detail: fmt.Sprintf("NOSPACE came back %d ms after the release began", l.relatchAtMs)})
		default:
			out = append(out, runner.Verdict{Name: "relatch_lands_at_500ms", State: runner.Fail,
				Detail: fmt.Sprintf("NOSPACE came back %d ms after the release began, outside the 250–1000 ms the law predicts at 2 MiB", l.relatchAtMs)})
		}
	}
	// 2. the two-step exit: the defrag alone must NOT restore writes; the disarm must.
	switch {
	case l.probeAfterDefrag.OK:
		out = append(out, runner.Verdict{Name: "two_step_exit_order", State: runner.Fail,
			Detail: "a write was accepted right after the defrag, so the alarm is not a second wheel in this run"})
	case !l.probeAfterDisarm.OK:
		out = append(out, runner.Verdict{Name: "two_step_exit_order", State: runner.Fail,
			Detail: fmt.Sprintf("a write was still refused after the disarm (%q)", l.probeAfterDisarm.Err)})
	default:
		out = append(out, runner.Verdict{Name: "two_step_exit_order", State: runner.Pass,
			Detail: fmt.Sprintf("refused after the defrag (%s, file %d B) and accepted after the disarm (file %d B)",
				l.probeAfterDefrag.Alarms, l.probeAfterDefrag.DBSize, l.probeAfterDisarm.DBSize)})
	}
	return out
}

// lifecycleCostFromEnv is the disk model this cell declared, read from the same env the world reads
// (lifecycleWorldFromEnv applies DSTPIN, so the pins arrive as world fields).
func lifecycleCostFromEnv() seam.FileCost {
	w := lifecycleWorldFromEnv()
	return w.config().FileCost()
}
