package etcd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"
	export "github.com/lawRathod/GoDES/export/seam"
	"github.com/lawRathod/GoDES/faults/machine"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestDisk(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "disk" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=disk (it measures what a slow device costs per write, and what stays behind)")
	}
	w := diskWorldFromEnv()
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: "disk-" + w.arm(),
		Seeds:  []int64{1},
		Budget: 10 * time.Minute,
		// Determinism is not claimed: concurrent writers race on the apply path by design, and the cell's
		// question is what the race costs.
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		Horizon:     core.SimTime(w.Puts*w.EveryMs + 30_000),
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.disk = w
			if e.Schedule != nil {
				s.diskScheduleN = len(e.Schedule.Faults())
			}
			s.diskWinStart, s.diskWinEnd = ioWindow(e)
			return s, nil
		},
		World:    func(seed int64) any { return w },
		Details:  func(s *System) any { return s.diskReport() },
		Drive:    func(rt *testing.T, s *System) error { return s.DriveDisk() },
		Checks:   func(s *System) []runner.Verdict { return s.DiskChecks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() + " " + w.String() },
		Monitor:  func(s *System) string { return s.Monitor() },
		// One point per completed write: the phase split IS the series, and a scalar p50 cannot show that the
		// cost arrived with the window and left with it.
		Samples: func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"lat_ms":      "ms",
			"phase_pre":   "0/1",
			"phase_in":    "0/1",
			"phase_post":  "0/1",
			"p50_ms":      "ms",
			"p90_ms":      "ms",
			"err":         "0/1",
			"fsyncs":      "count",
			"lag_entries": "entries",
		},
		Deadlines: func(s *System) map[string]int {
			out := map[string]int{"writes_per_writer": w.Puts, "pace": w.EveryMs}
			if w.TimeoutMs > 0 {
				out["client_deadline"] = w.TimeoutMs
			}
			return out
		},
	})
}

// ioWindow returns the armed machine.io window in absolute run ms, or (-1,-1) when nothing is armed.
func ioWindow(e runner.Env) (int64, int64) {
	if e.Schedule == nil {
		return -1, -1
	}
	for _, w := range e.Schedule.ResolvedWindows() {
		if !w.Resolved || w.Site != "machine.io" {
			continue
		}
		end := w.EndMs
		if end == 0 {
			end = 1 << 30
		}
		return w.StartMs, end
	}
	return -1, -1
}

func (s *System) DriveDisk() error {
	w := s.disk
	origin := time.Now()
	elapsedMs := func() int64 { return time.Since(origin).Milliseconds() }
	absoluteMs := func() int64 { return int64(time.Since(s.runStart).Milliseconds()) }

	s.diskFirstWriteAbs = absoluteMs()
	s.diskFirstWriteAbs = int64(time.Since(s.runStart).Milliseconds())
	s.diskIONowStart = int64(machine.Now())
	fsyncsBefore := export.SeamIORead()
	phases := map[string]*phaseAgg{"pre": {}, "in": {}, "post": {}}
	phaseOf := func(at int64) string {
		switch {
		case s.diskWinStart < 0:
			// Nothing armed: there is no window, so the whole run is one phase.
			return "in"
		case at < s.diskWinStart:
			return "pre"
		case at < s.diskWinEnd:
			return "in"
		default:
			return "post"
		}
	}

	val := strings.Repeat("v", w.ValueBytes)
	type result struct {
		lat int64
		err error
		key string
	}
	latencies := make(chan result, 8192)
	var doneWG = make(chan struct{}, w.Writers)
	for i := 0; i < w.Writers; i++ {
		go func(i int) {
			defer func() { doneWG <- struct{}{} }()
			pace := time.NewTicker(time.Duration(max(w.EveryMs, 1)) * time.Millisecond)
			defer pace.Stop()
			for j := 0; j < w.Puts; j++ {
				if j > 0 {
					<-pace.C
				}
				ctx := context.Background()
				var cancel context.CancelFunc
				if w.TimeoutMs > 0 {
					ctx, cancel = context.WithTimeout(ctx, time.Duration(w.TimeoutMs)*time.Millisecond)
				}
				t0 := time.Now()
				_, err := s.cli.Put(ctx, fmt.Sprintf("d%02d-%05d", i, j), val)
				if cancel != nil {
					cancel()
				}
				latencies <- result{lat: time.Since(t0).Milliseconds(), err: err, key: fmt.Sprintf("d%02d-%05d", i, j)}
			}
		}(i)
	}
	// One receiver, so the phase tag is taken where the write COMPLETED (the window gate judges the
	// fsyncs a write caused, not the moment it was issued).
	var failedKeys []string
	for got := 0; got < w.Writers*w.Puts; got++ {
		r := <-latencies
		at := elapsedMs()
		ph := phaseOf(absoluteMs())
		phases[ph].add(r.lat, r.err)
		if r.err != nil {
			failedKeys = append(failedKeys, r.key)
		}
		errv := 0.0
		if r.err != nil {
			errv = 1
		}
		pre, in, post := 0.0, 0.0, 0.0
		switch ph {
		case "pre":
			pre = 1
		case "in":
			in = 1
		case "post":
			post = 1
		}
		s.recordSample(at, map[string]float64{
			"lat_ms":     float64(r.lat),
			"phase_pre":  pre,
			"phase_in":   in,
			"phase_post": post,
			"err":        errv,
		})
	}
	for i := 0; i < w.Writers; i++ {
		<-doneWG
	}
	s.diskFsyncs = export.SeamIORead() - fsyncsBefore

	var raftIndex, applied uint64
	var dbSize int64
	if st, err := s.cli.Status(context.Background(), s.endpoint()); err == nil {
		raftIndex, applied, dbSize = st.RaftIndex, st.RaftAppliedIndex, st.DbSize
	}
	lagAtQuiesce := int64(raftIndex) - int64(applied)
	drainMs := int64(-1)
	if lagAtQuiesce > 0 {
		for i := 0; i < 400; i++ {
			time.Sleep(25 * time.Millisecond) // virtual
			st, err := s.cli.Status(context.Background(), s.endpoint())
			if err != nil {
				continue
			}
			if st.RaftAppliedIndex >= st.RaftIndex {
				drainMs = int64(i+1) * 25
				raftIndex, applied = st.RaftIndex, st.RaftAppliedIndex
				break
			}
		}
	} else {
		drainMs = 0
	}
	// A Put that returned an error may still have been applied: the client's deadline is not the
	// system's. Count how many of the FAILED writes are in the store, which is the only way to know.
	present, checked := 0, 0
	ctx := context.Background()
	for _, k := range failedKeys {
		if checked >= 200 {
			break
		}
		checked++
		if resp, err := s.cli.Get(ctx, k); err == nil && len(resp.Kvs) > 0 {
			present++
		}
	}
	s.diskPhases = phases
	for _, p := range phases {
		p.finish()
	}
	s.diskFailed, s.diskGhostChecked, s.diskGhostPresent = len(failedKeys), checked, present
	s.diskLag, s.diskDrainMs = lagAtQuiesce, drainMs
	s.diskRaft, s.diskApplied, s.diskDBSize = raftIndex, applied, dbSize
	s.diskVirtualMs = elapsedMs()
	s.diskIONowEnd = int64(machine.Now())
	// The drain and the ghost count are the cell's two end-state claims, so they go in the series too: the
	// phase series ends where the load ended, and these two are the residue it left.
	s.recordSample(s.diskVirtualMs, map[string]float64{
		"fsyncs":      float64(s.diskFsyncs),
		"lag_entries": float64(lagAtQuiesce),
		"p50_ms":      float64(phases["in"].P50),
		"p90_ms":      float64(phases["in"].P90),
	})
	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(ctx)
	s.ran = true
	s.obs = s.assemble()
	return nil
}

func (s *System) diskReport() map[string]any {
	ph := map[string]any{}
	for name, p := range s.diskPhases {
		ph[name] = p
	}
	return map[string]any{
		"writers":            s.disk.Writers,
		"every_ms":           s.disk.EveryMs,
		"value_bytes":        s.disk.ValueBytes,
		"timeout_ms":         s.disk.TimeoutMs,
		"puts":               s.disk.Puts,
		"written":            s.disk.Writers * s.disk.Puts,
		"fsyncs":             s.diskFsyncs,
		"fsyncs_per_write":   float64(s.diskFsyncs) / float64(max(s.disk.Writers*s.disk.Puts, 1)),
		"virtual_ms":         s.diskVirtualMs,
		"raft_index":         s.diskRaft,
		"applied_index":      s.diskApplied,
		"db_size":            s.diskDBSize,
		"lag_at_quiesce":     s.diskLag,
		"drained_in_ms":      s.diskDrainMs,
		"failed":             s.diskFailed,
		"ghost_checked":      s.diskGhostChecked,
		"ghost_present":      s.diskGhostPresent,
		"phases":             ph,
		"alarms":             s.Monitor(),
		"io_now_start":       s.diskIONowStart,
		"io_now_end":         s.diskIONowEnd,
		"io_window_start_ms": s.diskWinStart,
		"io_window_end_ms":   s.diskWinEnd,
		"first_write_abs_ms": s.diskFirstWriteAbs,
		"sched_faults":       s.diskScheduleN,
	}
}

// DiskChecks are the two things an operator believes about a slow device: that a failed write did not
// happen, and that when the device recovers so does the latency.
func (s *System) DiskChecks() []runner.Verdict {
	out := []runner.Verdict{}
	// 1. A Put that returned an error did not apply. `present_anyway` is the fraction that did.
	if s.diskGhostChecked == 0 {
		out = append(out, runner.Verdict{Name: "failed_writes_are_not_applied", State: runner.Na,
			Detail: "no write failed in this cell, so there is nothing to follow"})
	} else if s.diskGhostPresent > 0 {
		out = append(out, runner.Verdict{Name: "failed_writes_are_not_applied", State: runner.Fail,
			Detail: fmt.Sprintf("%d of %d failed write(s) (%.0f%%) are in the store: the client was told the write failed and it applied",
				s.diskGhostPresent, s.diskGhostChecked, 100*float64(s.diskGhostPresent)/float64(s.diskGhostChecked))})
	} else {
		out = append(out, runner.Verdict{Name: "failed_writes_are_not_applied", State: runner.Pass,
			Detail: fmt.Sprintf("%d failed write(s) checked, none applied", s.diskGhostChecked)})
	}
	// 2. The cost leaves with the trigger. Compared INSIDE one cell, so the phases share a world.
	pre, in, post := s.diskPhases["pre"], s.diskPhases["in"], s.diskPhases["post"]
	switch {
	case pre == nil || post == nil || pre.Writes == 0 || post.Writes == 0:
		out = append(out, runner.Verdict{Name: "latency_returns_when_the_device_recovers", State: runner.Na,
			Detail: "this arm has no pre-window or no post-window writes: nothing to compare the episode against"})
	case post.P50 > 2*pre.P50 && post.P50 > pre.P50+5:
		out = append(out, runner.Verdict{Name: "latency_returns_when_the_device_recovers", State: runner.Fail,
			Detail: fmt.Sprintf("post-window p50 %d ms vs pre-window %d ms (in-window %d ms): the cost outlived the window",
				post.P50, pre.P50, in.P50)})
	default:
		out = append(out, runner.Verdict{Name: "latency_returns_when_the_device_recovers", State: runner.Pass,
			Detail: fmt.Sprintf("pre %d ms, in %d ms, post %d ms (p50): absorbed, not retained", pre.P50, in.P50, post.P50)})
	}
	// 3. A backlog left at quiesce drains on its own.
	if s.diskLag <= 0 {
		out = append(out, runner.Verdict{Name: "backlog_drains_when_the_load_stops", State: runner.Pass,
			Detail: "no apply lag at quiesce"})
	} else if s.diskDrainMs < 0 {
		out = append(out, runner.Verdict{Name: "backlog_drains_when_the_load_stops", State: runner.Fail,
			Detail: fmt.Sprintf("%d entr(ies) still unapplied after the load stopped and 10 s of virtual time", s.diskLag)})
	} else {
		out = append(out, runner.Verdict{Name: "backlog_drains_when_the_load_stops", State: runner.Pass,
			Detail: fmt.Sprintf("%d entr(ies) drained in %d ms", s.diskLag, s.diskDrainMs)})
	}
	return out
}
