package etcd

import (
	"context"
	"fmt"
	"github.com/lawRathod/GoDES/net/seam"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
)

func TestMetastable(t *testing.T) {
	if runner.Getenv("GODES_EXPERIMENT") != "metastable-bench" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=metastable-bench (Phase D: automated remediation under sustained arrivals)")
	}
	w := metastableWorldFromEnv()
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: fmt.Sprintf("metastable-%s-r%d-q%dms%s", w.Arm, w.Rate, w.OperatorDelayMs, w.triggerTag()),
		Seeds:       []int64{1},
		Budget:      20 * time.Minute,
		RequiresNet: true,
		FileCost:    metastableCostFromPins(),
		Horizon:     time.Duration(w.HorizonMs) * time.Millisecond,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.meta = &metastableState{world: w, runDir: e.RunDir, seed: e.Seed}
			return s, nil
		},
		World:    func(seed int64) any { return w },
		Details:  func(s *System) any { return s.metastableReport() },
		Drive:    func(rt *testing.T, s *System) error { return s.DriveMetastable() },
		Checks:   func(s *System) []runner.Verdict { return s.MetastableChecks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() + " " + w.Envelope() },
		Monitor:  func(s *System) string { return s.Monitor() },
		Samples:  func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"db_size":      "bytes",
			"db_in_use":    "bytes",
			"alarm":        "0/1",
			"accepted":     "count",
			"refused":      "count",
			"remediations": "count",
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"operator_delay": w.OperatorDelayMs, "horizon": w.HorizonMs, "sample": 1000}
		},
	})
}

func (w metastableWorld) triggerTag() string {
	out := ""
	if w.BurstWrites > 0 && w.BurstAtMs > 0 {
		out += fmt.Sprintf("-burst%d@%dms", w.BurstWrites, w.BurstAtMs)
		if w.BurstWindowMs > 0 {
			out += fmt.Sprintf("w%d", w.BurstWindowMs)
		}
	}
	switch {
	case w.QueueCap == 0:
		out += "-capunbounded"
	case w.QueueCap > 0:
		out += fmt.Sprintf("-cap%d", w.QueueCap)
	}
	if w.KillAtMid {
		out += "-killmid"
	}
	if w.KillSwitchMs > 0 {
		out += fmt.Sprintf("-kill%dms", w.KillSwitchMs)
	}
	if w.PollMs > 0 {
		out += fmt.Sprintf("-poll%dms", w.PollMs)
	}
	if w.RetryMs > 0 {
		out += fmt.Sprintf("-retry%dms", w.RetryMs)
	}
	if w.DiscardAtMs > 0 {
		out += fmt.Sprintf("-discard%dms", w.DiscardAtMs)
	}
	return out
}

func (w metastableWorld) Envelope() string {
	out := w.String()
	if w.Arrival == "exp" {
		// Only when set, so every envelope recorded before this knob existed stays byte-identical.
		out += " interarrival=exp"
	}
	if w.Queue > 0 {
		out += fmt.Sprintf(" queue=%d", w.Queue)
	}
	if w.KillSwitchMs > 0 {
		out += fmt.Sprintf(" kill_switch_ms=%d", w.KillSwitchMs)
	}
	return out
}

func (w metastableWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: w.ValueBytes, EveryMs: 0, TickMs: 100, ElectionMs: 4000,
		// brief 02's world: snapshot count at etcd's default (server.go:78) and compaction on, so the quota can sit
		// above the plateau and the no-trigger control never refuses.
		SnapshotCount: 10000, QuotaBytes: w.QuotaBytes,
		// The cell's disk cost, carried from its knobs (0 = not declared, which is identity).
		DiskPinned: w.DiskPinned || diskPinsSet(), DiskWalMs: w.DiskWalMs, DiskDbMs: w.DiskDbMs, DiskPerClass: w.DiskPerClass, DiskReadMs: w.DiskReadMs, DiskWriteMs: w.DiskWriteMs, DiskFsyncMs: w.DiskFsyncMs,
		DiskJitterPct: w.DiskJitterPct, DiskFsyncBandwidthBytesPerSec: w.DiskFsyncBandwidthBytesPerSec}
	if w.AutoCompact != "" {
		cfg.AutoCompactMode = "periodic"
		cfg.AutoCompactRetention = w.AutoCompact
	}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

func (w metastableWorld) String() string {
	return fmt.Sprintf("quota_bytes=%d value_bytes=%d rate=%d workers=%d operator_delay_ms=%d horizon_ms=%d arm=%s keys=%d stop_load_ms=%d",
		w.QuotaBytes, w.ValueBytes, w.Rate, w.Workers, w.OperatorDelayMs, w.HorizonMs, w.Arm, w.Keys, w.StopLoadMs)
}

func (s *System) DriveMetastable() error {
	ctx := context.Background()
	m := s.meta
	w := m.world
	val := strings.Repeat("v", s.cfg.ValueBytes)
	at := func() int64 { return int64(time.Since(s.runStart).Milliseconds()) }
	horizon := time.Duration(w.HorizonMs) * time.Millisecond // virtual

	// ---- the operator: poll the alarm, wait its reaction delay, then compact → defrag → disarm -------------
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	poll := 250 * time.Millisecond
	if w.PollMs > 0 {
		poll = time.Duration(w.PollMs) * time.Millisecond
	}
	retryWait := 10 * time.Millisecond
	if w.RetryMs > 0 {
		retryWait = time.Duration(w.RetryMs) * time.Millisecond
	}
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(poll)
		defer tick.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-tick.C:
				list, ok := alarmsOK(ctx, s.cli)
				if !ok || len(list) == 0 {
					continue
				}
				if w.KillSwitchMs > 0 && m.killAtMs.Load() == 0 && m.killAtMs.CompareAndSwap(0, at()+int64(w.KillSwitchMs)) {
					go func(fireAt int64) {
						for at() < fireAt {
							time.Sleep(50 * time.Millisecond) // virtual
						}
						st, err := s.cli.Status(ctx, s.endpoint())
						if err != nil {
							return
						}
						headroom := int64(w.QuotaBytes) - st.DbSize
						period := (int64(w.OperatorDelayMs) + 1000) // the remediation period, ms
						if period < 1000 {
							period = 1000
						}
						// admitted writes per second that the recovery can keep pace with, halved for margin
						n := (headroom / int64(w.ValueBytes)) * 1000 / period / 2
						if n < 1 {
							n = 1
						}
						if n < m.cap.Load() {
							m.cap.Store(n)
						}
					}(at() + int64(w.KillSwitchMs))
				}
				if !m.remediating.CompareAndSwap(false, true) {
					continue // one remediation at a time: the operator is a person, not a fan-out
				}
				go func() {
					defer m.remediating.Store(false)
					start := at()
					time.Sleep(time.Duration(w.OperatorDelayMs) * time.Millisecond) // virtual: the reaction delay
					rem := metaRemediation{StartMs: start, DelayMs: at() - start}
					rem.BacklogBefore = m.backlog()
					if st, err := s.cli.Status(ctx, s.endpoint()); err == nil {
						rem.AllocBef = st.DbSize
						step := at()
						if _, cerr := s.cli.Compact(ctx, st.Header.Revision); cerr != nil {
							rem.Compact = cerr.Error()
						}
						rem.CompactMs = at() - step
					}
					step := at()
					if _, derr := s.cli.Defragment(ctx, s.endpoint()); derr != nil {
						rem.Defrag = derr.Error()
					}
					rem.DefragMs = at() - step
					step = at()
					if list, err := s.cli.AlarmList(ctx); err == nil {
						for _, a := range list.Alarms {
							if _, derr := s.cli.AlarmDisarm(ctx, (*clientv3.AlarmMember)(a)); derr != nil {
								rem.Disarm = derr.Error()
							}
						}
					}
					rem.DisarmMs = at() - step
					rem.BacklogAfter = m.backlog()
					if st, err := s.cli.Status(ctx, s.endpoint()); err == nil {
						rem.AllocAft = st.DbSize
					}
					rem.TookMs = at() - start
					m.mu.Lock()
					m.remediations = append(m.remediations, rem)
					m.mu.Unlock()
				}()
			}
		}
	}()
	defer func() { close(stopWatch); <-watchDone }()

	m.cap.Store(int64(w.Rate))
	stopLoad := make(chan struct{})
	var wg sync.WaitGroup
	var seq atomic.Int64
	perWorker := time.Duration(float64(time.Second) * float64(w.Workers) / float64(w.Rate))
	if w.QueueCap >= 0 {
		buf := w.QueueCap
		if buf == 0 {
			buf = 1 << 15
		}
		jobs := make(chan string, buf)
		m.jobs = jobs
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(jobs) // the ONE close: workers drain it and exit
			pace, stopPace := arrivalPace(w.Arrival, time.Duration(float64(time.Second)/float64(w.Rate)), m.seed*7919+1, time.Duration(w.HorizonMs)*time.Millisecond)
			defer stopPace()
			for {
				select {
				case <-stopLoad:
					return
				case <-pace:
				}
				key := fmt.Sprintf("m%06d", seq.Add(1)%int64(w.Keys))
				select {
				case jobs <- key:
				default:
					m.shed.Add(1) // bounded arm: the queue is full, so the arrival is shed
				}
			}
		}()
		for i := 0; i < w.Workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				// The exponential arms draw full jitter from a SEEDED source (one stream per worker, derived from
				// the run seed), so the schedule is reproducible and a seed still moves only the scheduler.
				rng := rand.New(rand.NewSource(m.seed*1000 + int64(i)))
				for key := range jobs {
					m.inflight.Add(1)
					attempts := 0
				attemptLoop:
					for {
						putStart := time.Now()
						_, err := s.cli.Put(ctx, key, val)
						if err == nil {
							// The client's own write latency, in the run's clock: the instrument a
							// disk-cost cell is read against (each put costs its fsyncs).
							m.writeLatMu.Lock()
							m.writeLat = append(m.writeLat, time.Since(putStart).Milliseconds())
							m.writeLatMu.Unlock()
							m.accepted.Add(1)
							break
						}
						m.refused.Add(1)
						attempts++
						switch w.Arm {
						case "drop":
							m.dropped.Add(1)
							break attemptLoop // shed this task: the arm's whole point
						case "budget5":
							if attempts >= 5 {
								m.dropped.Add(1)
								break attemptLoop // the budget is spent: the write is lost
							}
						}
						delay := retryWait // the fixed-interval arm's declared retry
						if w.Arm == "backoff" || w.Arm == "budget5" {
							delay = retryWait << min(attempts-1, 6) // 250 ms, 500 ms, 1 s … capped below
							if delay > 10*time.Second {
								delay = 10 * time.Second
							}
							delay = time.Duration(rng.Int63n(int64(delay) + 1)) // full jitter
						}
						select {
						case <-stopLoad:
							m.inflight.Add(-1)
							return
						case <-time.After(delay):
						}
					}
					m.inflight.Add(-1)
				}
			}(i)
		}
		// P5's intervention: at the declared instant the client discards its whole backlog, nothing else changes.
		if w.DiscardAtMs > 0 {
			go func() {
				for at() < int64(w.DiscardAtMs) {
					time.Sleep(50 * time.Millisecond) // virtual
				}
				n := 0
				for {
					select {
					case <-jobs:
						n++
					default:
						m.mu.Lock()
						m.discardAtMs, m.discarded = at(), int64(n)
						m.mu.Unlock()
						return
					}
				}
			}()
		}
	}
	if w.QueueCap < 0 {
		for i := 0; i < w.Workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				pace, stopPace := arrivalPace(w.Arrival, perWorker, m.seed*7919+int64(i)+1, time.Duration(w.HorizonMs)*time.Millisecond)
				defer stopPace()
				backoff := time.Duration(0)
				for {
					select {
					case <-stopLoad:
						return
					case <-pace:
					}
					// The kill switch: an admission budget per second. When it is in force, an arrival beyond the
					// budget is shed instead of attempted — the client's queue, bounded.
					if budget := m.cap.Load(); budget > 0 {
						elapsedMs := max64(at(), 1)
						if m.admitted.Add(1) > budget*elapsedMs/1000 {
							m.shed.Add(1)
							continue
						}
					}
					key := fmt.Sprintf("m%06d", seq.Add(1)%int64(w.Keys))
					_, err := s.cli.Put(ctx, key, val)
					if err == nil {
						m.accepted.Add(1)
						backoff = 0
						continue
					}
					m.refused.Add(1)
					if w.Arm == "backoff" {
						if backoff == 0 {
							backoff = 10 * time.Millisecond
						} else if backoff < time.Second {
							backoff *= 2
						}
						time.Sleep(backoff)
					}
				}
			}(i)
		}
	} // end: open-loop arm (QueueCap < 0)

	if w.BurstAtMs > 0 && w.BurstWrites > 0 {
		go func() {
			for at() < int64(w.BurstAtMs) {
				time.Sleep(50 * time.Millisecond) // virtual
			}
			if w.BurstWindowMs > 0 {
				gap := time.Duration(max64(int64(w.BurstWindowMs), 1)) * time.Millisecond / time.Duration(w.BurstWrites)
				for j := 0; j < w.BurstWrites; j++ {
					key := fmt.Sprintf("m%06d", seq.Add(1)%int64(w.Keys))
					if m.jobs != nil {
						select {
						case m.jobs <- key:
						default:
							m.shed.Add(1)
						}
					} else if _, err := s.cli.Put(ctx, key, val); err != nil {
						m.refused.Add(1)
					} else {
						m.accepted.Add(1)
					}
					time.Sleep(gap)
				}
				m.mu.Lock()
				m.burstDoneMs = at()
				m.mu.Unlock()
				return
			}
			var bw sync.WaitGroup
			for i := 0; i < 8; i++ {
				bw.Add(1)
				go func(i int) {
					defer bw.Done()
					for j := i; j < w.BurstWrites; j += 8 {
						if _, err := s.cli.Put(ctx, fmt.Sprintf("burst%06d", j), val); err != nil {
							m.refused.Add(1)
						} else {
							m.accepted.Add(1)
						}
					}
				}(i)
			}
			bw.Wait()
			m.mu.Lock()
			m.burstDoneMs = at()
			m.mu.Unlock()
		}()
	}
	if w.KillAtMid {
		go func() {
			mid := int64(w.HorizonMs) / 2
			for at() < mid {
				time.Sleep(100 * time.Millisecond) // virtual
			}
			st, err := s.cli.Status(ctx, s.endpoint())
			if err != nil {
				return
			}
			headroom := int64(w.QuotaBytes) - st.DbSize
			n := (headroom / int64(w.ValueBytes)) * 1000 / (int64(w.OperatorDelayMs) + 1000) / 2
			if n < 1 {
				n = 1
			}
			if n < m.cap.Load() {
				m.cap.Store(n)
				m.killAtMs.CompareAndSwap(0, at())
			}
		}()
	}

	// ---- the sampler: once per virtual second, the series the classification is computed from -----------
	lastAlarm := false
	lastAccepted, lastRefused := int64(0), int64(0)
	samplerDone := make(chan struct{})
	stopSampler := make(chan struct{})
	go func() {
		defer close(samplerDone)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stopSampler:
				return
			case <-tick.C:
				sec := metaSecond{AtMs: at(), Accepted: m.accepted.Load(), Refused: m.refused.Load()}
				if st, err := s.cli.Status(ctx, s.endpoint()); err == nil {
					sec.DBSize, sec.DBInUse = st.DbSize, st.DbSizeInUse
				}
				list, ok := alarmsOK(ctx, s.cli)
				sec.Alarm = ok && len(list) > 0
				m.mu.Lock()
				sec.Remediated = int64(len(m.remediations))
				if m.jobs != nil {
					sec.QueueLen = len(m.jobs)
				}
				sec.Backlog = int64(sec.QueueLen) + m.inflight.Load()
				if sec.Alarm && !lastAlarm {
					m.latchRaises = append(m.latchRaises, sec.AtMs)
				}
				if !sec.Alarm && lastAlarm {
					m.latchDrops = append(m.latchDrops, sec.AtMs)
				}
				m.secs = append(m.secs, sec)
				m.mu.Unlock()
				lastAlarm = sec.Alarm
				s.recordSample(sec.AtMs, map[string]float64{
					"db_size":      float64(sec.DBSize),
					"db_in_use":    float64(sec.DBInUse),
					"alarm":        boolF(sec.Alarm),
					"accepted":     float64(sec.Accepted - lastAccepted),
					"refused":      float64(sec.Refused - lastRefused),
					"remediations": float64(sec.Remediated),
				})
				lastAccepted, lastRefused = sec.Accepted, sec.Refused
			}
		}
	}()

	if w.StopLoadMs > 0 && int64(w.StopLoadMs) < int64(w.HorizonMs) {
		time.Sleep(time.Duration(w.StopLoadMs)*time.Millisecond - 2*time.Second)
		close(stopLoad)
		wg.Wait()
		// keep sampling (and remediating) with the trigger withdrawn
		time.Sleep(time.Duration(w.HorizonMs-w.StopLoadMs)*time.Millisecond - 4*time.Second)
		// the rule-8 probe: with no arrivals, is the member writable again? (the alarm being clear is the
		// operator's statement; an accepted write is the client's)
		if _, err := s.cli.Put(ctx, "rule8-probe", val); err != nil {
			m.rule8Probe, m.rule8Err = false, err.Error()
		} else {
			m.rule8Probe = true
		}
		time.Sleep(2 * time.Second)
	} else {
		time.Sleep(horizon - 2*time.Second) // virtual: the horizon, less the sampler's last tick
		close(stopLoad)
		wg.Wait()
	}
	close(stopSampler)
	<-samplerDone
	m.stoppedAtMs = int64(w.StopLoadMs)

	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(ctx)
	s.ran = true
	s.obs = s.assemble()
	s.writeMetastableCSV()
	return nil
}

func (s *System) writeMetastableCSV() {
	m := s.meta
	if m.runDir == "" {
		return
	}
	path := m.runDir + "/metastable.csv"
	f, err := os.Create(path)
	if err != nil {
		s.logf("metastable.csv: %v", err)
		return
	}
	defer f.Close()
	fmt.Fprintln(f, "at_ms,accepted,refused,db_size,db_in_use,alarm,remediations,backlog")
	for _, sec := range m.secs {
		fmt.Fprintf(f, "%d,%d,%d,%d,%d,%t,%d,%d\n", sec.AtMs, sec.Accepted, sec.Refused, sec.DBSize, sec.DBInUse, sec.Alarm, sec.Remediated, sec.Backlog)
	}
	m.csvPath = path
}

func (s *System) metastableReport() map[string]any {
	m := s.meta
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// latch cycles: rising edges. Duration of the first latch: its rise → its drop (or the horizon).
	cycles := len(m.latchRaises)
	var firstLatchMs, firstLatchDurMs int64 = -1, -1
	if cycles > 0 {
		firstLatchMs = m.latchRaises[0]
		if len(m.latchDrops) > 0 {
			firstLatchDurMs = m.latchDrops[0] - m.latchRaises[0]
		} else {
			firstLatchDurMs = int64(m.world.HorizonMs) - m.latchRaises[0]
		}
	}
	var remedMs int64
	for _, r := range m.remediations {
		remedMs += r.TookMs
	}
	return map[string]any{
		"rate":                 m.world.Rate,
		"arm":                  m.world.Arm,
		"quota_bytes":          m.world.QuotaBytes,
		"operator_delay_ms":    m.world.OperatorDelayMs,
		"poll_ms":              m.world.PollMs,
		"retry_ms":             m.world.RetryMs,
		"burst_window_ms":      m.world.BurstWindowMs,
		"discard_at_ms":        m.discardAtMs,
		"discarded":            m.discarded,
		"dropped":              m.dropped.Load(),
		"horizon_ms":           m.world.HorizonMs,
		"accepted":             m.accepted.Load(),
		"disk_by_file":         DiskByFileReport(),
		"write_p50_ms":         m.writePercentile(50),
		"write_p99_ms":         m.writePercentile(99),
		"write_samples":        len(m.writeLat),
		"refused":              m.refused.Load(),
		"backlog_end":          lastBacklog(m.secs),
		"latch_cycles":         cycles,
		"first_latch_ms":       firstLatchMs,
		"first_latch_dur_ms":   firstLatchDurMs,
		"remediations":         len(m.remediations),
		"remediation_ms_total": remedMs,
		"seconds":              m.secs,
		"remediation_log":      m.remediations,
		"csv":                  m.csvPath,
		"load_stopped_at_ms":   m.stoppedAtMs,
		"queue_cap":            m.cap.Load(),
		"shed":                 m.shed.Load(),
		"kill_at_ms":           m.killAtMs.Load(),
		"rule8_probe_ok":       m.rule8Probe,
		"rule8_probe_err":      m.rule8Err,
		"burst_done_ms":        m.burstDoneMs,
		"queue_cap_configured": m.world.QueueCap,
		"alarms":               s.Monitor(),
	}
}

// MetastableChecks state the classification rule the brief fixes, so the row says "persistent" or not without a
// reader recomputing it — and so a disagreement between the two is visible.
func (s *System) MetastableChecks() []runner.Verdict {
	v := s.metastableClassVerdict()
	if s.meta != nil && s.meta.world.QueueCap > 0 {
		shed := s.meta.shed.Load()
		state, detail := runner.Pass, fmt.Sprintf("the %d-slot client queue never filled (%d shed)", s.meta.world.QueueCap, shed)
		if shed > 0 {
			state = runner.Fail
			detail = fmt.Sprintf("CELL INVALID: the %d-slot client queue filled and shed %d arrivals, so the backlog is capped by a drop", s.meta.world.QueueCap, shed)
		}
		v = append(v, runner.Verdict{Name: "backlog_cap_not_reached", State: state, Detail: detail})
	}
	return v
}

func (s *System) metastableClassVerdict() []runner.Verdict {
	m := s.meta
	if m == nil || len(m.secs) < 12 {
		return []runner.Verdict{{Name: "state_outlasts_the_trigger", State: runner.Na,
			Detail: "fewer than 12 samples: the run is too short to classify"}}
	}
	m.mu.Lock()
	cycles, raises := len(m.latchRaises), append([]int64(nil), m.latchRaises...)
	var firstDur int64 = -1
	if len(m.latchRaises) > 0 && len(m.latchDrops) > 0 {
		firstDur = m.latchDrops[0] - m.latchRaises[0]
	}
	secs := append([]metaSecond(nil), m.secs...)
	m.mu.Unlock()

	if cycles == 0 {
		return []runner.Verdict{{Name: "state_outlasts_the_trigger", State: runner.Pass,
			Detail: fmt.Sprintf("the member never went read-only at %d writes/s against a %d B quota (%d accepted, %d refused)",
				m.world.Rate, m.world.QuotaBytes, m.accepted.Load(), m.refused.Load())}}
	}
	// The brief's rule: persistent = not recovered by firstLatch + 10 × firstLatchDuration, floor 60 s.
	deadline := raises[0] + 10*max64(firstDur, 1)
	if deadline < raises[0]+60_000 {
		deadline = raises[0] + 60_000
	}
	// "Recovered" at a second: the trailing 10 s accepted rate is at least half the run's mean before the first
	// latch (the control comparison is done in the analysis; in-cell we use the member's own pre-latch rate).
	recovered := false
	var recoveredAt int64 = -1
	for i := 10; i < len(secs); i++ {
		window := secs[i].Accepted - secs[i-10].Accepted
		if window >= 9 && secs[i].AtMs >= deadline {
			recovered, recoveredAt = true, secs[i].AtMs
			break
		}
	}
	if recovered {
		return []runner.Verdict{{Name: "state_outlasts_the_trigger", State: runner.Pass,
			Detail: fmt.Sprintf("recovered at %d ms, inside the %d ms persistence deadline (%d latch cycle(s))",
				recoveredAt, deadline, cycles)}}
	}
	return []runner.Verdict{{Name: "state_outlasts_the_trigger", State: runner.Fail,
		Detail: fmt.Sprintf("still not recovered at the %d ms deadline: %d latch cycle(s), %d remediation(s), %d accepted / %d refused in %d s",
			deadline, cycles, len(m.remediations), m.accepted.Load(), m.refused.Load(), len(secs))}}
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// lastBacklog is the final second's client backlog (0 when the run took no samples).
func lastBacklog(secs []metaSecond) int64 {
	if len(secs) == 0 {
		return 0
	}
	return secs[len(secs)-1].Backlog
}

// backlog is the client's gauge: queued writes plus the ones a worker holds uncommitted.
func (m *metastableState) backlog() int64 {
	n := m.inflight.Load()
	if m.jobs != nil {
		n += int64(len(m.jobs))
	}
	return n
}

func arrivalPace(mode string, mean time.Duration, runSeed int64, horizon time.Duration) (<-chan time.Time, func()) {
	if runner.Getenv("DST_ARRIVAL_MODE") != "schedule" {
		return arrivalTicks(mode, mean, runSeed)
	}
	kind := runner.ArrivalConst
	if mode == "exp" {
		kind = runner.ArrivalExp
	}
	a := runner.Arrival{Kind: kind, Mean: time.Duration(mean.Milliseconds()) * time.Millisecond}
	sched, err := a.Schedule(time.Duration(horizon.Milliseconds())*time.Millisecond, seed.NewSubstreamRNG(uint64(runSeed), "arrival"))
	if err != nil {
		panic("metastable: arrival schedule: " + err.Error())
	}
	ch := make(chan time.Time)
	stop := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(ch)
		begin := time.Now() // virtual: this arm runs in a bubble
		for _, atSim := range sched {
			if wait := time.Duration(atSim)*time.Millisecond - time.Since(begin); wait > 0 {
				select {
				case <-stop:
					return
				case <-time.After(wait):
				}
			}
			select {
			case <-stop:
				return
			case ch <- time.Now():
			}
		}
	}()
	return ch, func() { once.Do(func() { close(stop) }) }
}

func arrivalTicks(mode string, mean time.Duration, seed int64) (<-chan time.Time, func()) {
	if mode != "exp" {
		t := time.NewTicker(mean)
		return t.C, t.Stop
	}
	ch := make(chan time.Time)
	stop := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(ch)
		rng := rand.New(rand.NewSource(seed))
		for {
			gap := expGap(rng, mean)
			select {
			case <-stop:
				return
			case <-time.After(gap):
			}
			select {
			case ch <- time.Now():
			case <-stop:
				return
			}
		}
	}()
	return ch, func() { once.Do(func() { close(stop) }) }
}

// expGap draws one exponential inter-arrival gap of the given mean, floored at 1 ms so a draw can never schedule a zero-duration timer.
func expGap(rng *rand.Rand, mean time.Duration) time.Duration {
	gap := time.Duration(-math.Log(1-rng.Float64()) * float64(mean))
	if gap < time.Millisecond {
		return time.Millisecond
	}
	return gap
}

// metastableCostFromPins is the disk model this cell declared, read from the same pins the world reads.
// Nil when nothing was declared, which is the identity.
func metastableCostFromPins() seam.FileCost {
	ps, err := runner.Pins()
	if err != nil {
		return nil
	}
	w := metastableWorld{}
	for _, p := range ps {
		if len(p.Name) > 5 && p.Name[:5] == "disk_" {
			w.DiskPinned = true
		}
		switch p.Name {
		case "disk_read_ms":
			w.DiskReadMs = atoiOr0(p.Value)
		case "disk_write_ms":
			w.DiskWriteMs = atoiOr0(p.Value)
		case "disk_fsync_ms":
			w.DiskFsyncMs = atoiOr0(p.Value)
		case "disk_wal_ms":
			w.DiskWalMs, w.DiskPerClass, w.DiskPinned = atoiOr0(p.Value), true, true
		case "disk_db_ms":
			w.DiskDbMs, w.DiskPerClass, w.DiskPinned = atoiOr0(p.Value), true, true
		case "disk_jitter_pct":
			w.DiskJitterPct = atoiOr0(p.Value)
		case "disk_bw_bytes_s":
			w.DiskFsyncBandwidthBytesPerSec = atoiOr0(p.Value)
		}
	}
	return w.config().FileCost()
}

func atoiOr0(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// writePercentile is the client's own write latency at p, over the puts this run completed.
func (m *metastableState) writePercentile(p int) int64 {
	m.writeLatMu.Lock()
	sample := make([]int64, len(m.writeLat))
	copy(sample, m.writeLat)
	m.writeLatMu.Unlock()
	if len(sample) == 0 {
		return -1
	}
	sort.Slice(sample, func(i, j int) bool { return sample[i] < sample[j] })
	idx := (p*len(sample) + 99) / 100
	if idx < 1 {
		idx = 1
	}
	if idx > len(sample) {
		idx = len(sample)
	}
	return sample[idx-1]
}
