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
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestChurn(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "churn" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=churn (it measures; its checks state the two things an operator expects to hold)")
	}
	w := churnWorldFromEnv()
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: "churn" + w.arm(),
		Seeds:  []int64{1},
		Budget: 10 * time.Minute,
		// Determinism is not claimed: the cell measures a ratio, and a second arm would double a 10-minute
		// cell to confirm an instrument the quiet bench already gates.
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		// The plan's length in VIRTUAL ms: every write, paced if the world paces. Under exponential arrivals
		// the schedule lives inside the same horizon, so the horizon must still cover the write count.
		Horizon: core.SimTime(w.Keys*w.Over*(w.EveryMs+1) + 1000),
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.churn = w
			if w.Arrival == "exp" {
				a := runner.Arrival{Kind: runner.ArrivalExp, Mean: core.SimTime(w.EveryMs)}
				sched, aerr := a.Schedule(core.SimTime(w.Keys*w.Over*w.EveryMs), core.NewSubstreamRNG(uint64(e.Seed), "arrival"))
				if aerr != nil {
					return nil, fmt.Errorf("churn arrival schedule: %w", aerr)
				}
				if len(sched) == 0 {
					// Metastable's precedent: a world the process cannot schedule is a hard failure, not a
					// cell whose envelope says exp while the driver silently runs the fixed cadence.
					return nil, fmt.Errorf("churn arrival schedule is empty: no exponential gap landed inside a %d ms horizon at a %d ms mean",
						w.Keys*w.Over*w.EveryMs, w.EveryMs)
				}
				s.churnArrival = sched
			}
			return s, nil
		},
		World:   func(seed int64) any { return w },
		Details: func(s *System) any { return s.churnReport() },
		Drive:   func(rt *testing.T, s *System) error { return s.DriveChurn() },
		Checks:  func(s *System) []runner.Verdict { return s.ChurnChecks() },
		Stop:    func(rt *testing.T, s *System) { s.Stop(rt) },
		// The world IS the identity here (there is no drawn knob): two churn cells differ only by these fields.
		Envelope: func(s *System) string { return s.churn.String() },
		Monitor:  func(s *System) string { return s.Monitor() },
		// The ratio is the claim, so it needs a series: the samples ARE the "straight line in writes".
		Samples: func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"db_size":         "bytes",
			"db_in_use":       "bytes",
			"size_to_logical": "ratio",
			"writes":          "count",
		},
		Deadlines: func(s *System) map[string]int {
			out := map[string]int{"writes": w.Keys * w.Over}
			if w.EveryMs > 0 {
				out["pace"] = w.EveryMs
			}
			return out
		},
	})
}

// DriveChurn is the cell: visit a fixed key set `over` times, sampling the node's own status, then compact and
// read the file again — the two numbers an operator would act on (`db_size` vs `db_size_in_use`).
func (s *System) DriveChurn() error {
	w := s.churn
	ctx := context.Background()
	val := strings.Repeat("v", w.ValueBytes)
	logical := w.logicalBytes()

	var pace *time.Ticker
	if w.EveryMs > 0 && len(s.churnArrival) == 0 {
		pace = time.NewTicker(time.Duration(w.EveryMs) * time.Millisecond)
		defer pace.Stop()
	}
	writes, errs := 0, 0
	var lastErr string
	// The cron-style remedy: a defrag every N seconds of virtual time, while the workload keeps arriving. Blocking
	// is fine here -- this is Drive, and the director's non-blocking rule is about Script steps.
	defragInterval := int64(w.DefragEveryS) * 1000
	nextDefrag := defragInterval
	defrags := 0
	s.churnFirstRefusalWrites, s.churnFirstRefusalAtMs = -1, -1
	oneWrite := func(keyIdx int) {
		if _, err := s.cli.Put(ctx, fmt.Sprintf("k%04d", keyIdx), val); err != nil {
			errs++
			lastErr = err.Error()
			if s.churnFirstRefusalWrites < 0 {
				s.churnFirstRefusalWrites = int64(writes)
				s.churnFirstRefusalAtMs = int64(time.Since(s.runStart).Milliseconds())
			}
		}
		writes++
		if w.SampleEvery > 0 && writes%w.SampleEvery == 0 {
			s.sampleChurn(writes, logical)
		}
		if defragInterval > 0 && int64(time.Since(s.runStart).Milliseconds()) >= nextDefrag {
			if _, derr := s.cli.Defragment(ctx, s.endpoint()); derr != nil {
				lastErr = derr.Error()
			} else {
				defrags++
			}
			nextDefrag += defragInterval
		}
	}
	if len(s.churnArrival) > 0 {
		for _, at := range s.churnArrival {
			if wait := at.Sub(time.Since(s.runStart).Milliseconds()); wait > 0 {
				time.Sleep(time.Duration(wait) * time.Millisecond) // virtual: the clock advances while Drive waits
			}
			oneWrite(writes % w.Keys) // the rotating key set: churn, not growth
			if writes >= w.Keys*w.Over {
				break
			}
		}
	} else {
		// The keys are visited in a rotating order, so the working set stays exactly `keys` wide: this is churn,
		// not growth.
		for round := 0; round < w.Over; round++ {
			for i := 0; i < w.Keys; i++ {
				if pace != nil {
					<-pace.C // virtual
				}
				oneWrite(i)
			}
		}
	}
	st, _ := s.cli.Status(ctx, s.endpoint())
	var dbSize, dbInUse, rev int64
	if st != nil {
		dbSize, dbInUse, rev = st.DbSize, st.DbSizeInUse, st.Header.Revision
	}
	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(ctx)
	s.ran = true
	s.obs = s.assemble()

	// What an operator's advice would be: does compaction change the file at all? This is the second half of
	// the cell, and the check below is what makes it verdict-shaped instead of a printed line.
	s.churnFinal = map[string]int64{"db_size": dbSize, "db_in_use": dbInUse, "writes": int64(writes), "errors": int64(errs),
		"first_refusal_writes": s.churnFirstRefusalWrites, "first_refusal_at_ms": s.churnFirstRefusalAtMs,
		"defrags": int64(defrags)}
	s.churnLastErr = lastErr
	s.churnRev = rev
	s.churnFsyncs = export.SeamIORead()
	if _, err := s.cli.Compact(ctx, rev); err != nil {
		s.churnCompactErr = err.Error()
	}
	time.Sleep(200 * time.Millisecond) // virtual: let the compaction land
	if st2, err := s.cli.Status(ctx, s.endpoint()); err == nil {
		s.churnAfter = map[string]int64{"db_size": st2.DbSize, "db_in_use": st2.DbSizeInUse}
		s.recordSample(int64(time.Since(s.runStart).Milliseconds()), map[string]float64{
			"db_size":         float64(st2.DbSize),
			"db_in_use":       float64(st2.DbSizeInUse),
			"size_to_logical": float64(st2.DbSize) / float64(logical),
			"writes":          float64(writes),
		})
	}
	return nil
}

// sampleChurn appends one point of the ratio series. Both numbers come from the node's own status, so the
// series is the node's testimony, not this bench's arithmetic.
func (s *System) sampleChurn(writes int, logical int64) {
	st, err := s.cli.Status(context.Background(), s.endpoint())
	if err != nil {
		return
	}
	s.recordSample(int64(time.Since(s.runStart).Milliseconds()), map[string]float64{
		"db_size":         float64(st.DbSize),
		"db_in_use":       float64(st.DbSizeInUse),
		"size_to_logical": float64(st.DbSize) / float64(logical),
		"writes":          float64(writes),
	})
}

func (s *System) churnReport() map[string]any {
	rep := map[string]any{"logical_bytes": s.churn.logicalBytes(), "rev": s.churnRev,
		"fsyncs": s.churnFsyncs, "last_err": s.churnLastErr, "compact_err": s.churnCompactErr}
	for k, v := range s.churnFinal {
		rep[k] = v
	}
	if d, ok := s.churnFinal["db_size"]; ok && d > 0 {
		rep["ratio_size"] = float64(d) / float64(s.churn.logicalBytes())
	}
	if d, ok := s.churnFinal["db_in_use"]; ok && d > 0 {
		rep["ratio_inuse"] = float64(d) / float64(s.churn.logicalBytes())
	}
	if st2, ok := s.churnAfter["db_size"]; ok {
		rep["after_compact_db_size"] = st2
		rep["after_compact_db_in_use"] = s.churnAfter["db_in_use"]
		rep["delta_size"] = st2 - s.churnFinal["db_size"]
		rep["delta_in_use"] = s.churnAfter["db_in_use"] - s.churnFinal["db_in_use"]
	}
	rep["alarms"] = s.Monitor()
	return rep
}

func (s *System) ChurnChecks() []runner.Verdict {
	out := []runner.Verdict{}
	// 1. "Compaction reclaims space" — the advice every guide gives. It reclaims in_use; the file is what the
	// quota gates on, and the file does not move.
	if after, ok := s.churnAfter["db_size"]; ok {
		dSize := after - s.churnFinal["db_size"]
		dUse := s.churnAfter["db_in_use"] - s.churnFinal["db_in_use"]
		if dSize < 0 {
			out = append(out, runner.Verdict{Name: "compaction_returns_space_to_the_file", State: runner.Pass,
				Detail: fmt.Sprintf("compaction shrank the file by %d B (in_use by %d B)", -dSize, -dUse)})
		} else {
			out = append(out, runner.Verdict{Name: "compaction_returns_space_to_the_file", State: runner.Fail,
				Detail: fmt.Sprintf("compaction freed %d B of in_use but the file moved by %d B; the quota gates on the file",
					-dUse, dSize)})
		}
	} else {
		out = append(out, runner.Verdict{Name: "compaction_returns_space_to_the_file", State: runner.Na,
			Detail: "the post-compaction status was never read"})
	}
	// 2. "Writes are refused only when the data does not fit." With no quota in the world this check has
	// nothing to say, and it says so rather than passing.
	if s.churn.QuotaBytes == 0 {
		out = append(out, runner.Verdict{Name: "writes_refused_only_past_the_quota", State: runner.Na,
			Detail: "no quota_bytes in this world (etcd's 2 GiB default), so there is no refusal to attribute"})
	} else if n := s.churnFinal["errors"]; n > 0 && s.churnFinal["db_in_use"] < int64(s.churn.QuotaBytes) {
		out = append(out, runner.Verdict{Name: "writes_refused_only_past_the_quota", State: runner.Fail,
			Detail: fmt.Sprintf("%d write(s) refused while in_use was %d B of a %d B quota",
				n, s.churnFinal["db_in_use"], s.churn.QuotaBytes)})
	} else {
		out = append(out, runner.Verdict{Name: "writes_refused_only_past_the_quota", State: runner.Pass,
			Detail: fmt.Sprintf("%d refusal(s) with in_use %d B of a %d B quota",
				n, s.churnFinal["db_in_use"], s.churn.QuotaBytes)})
	}
	return out
}
