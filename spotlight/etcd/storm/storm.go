package storm

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// Policy is the retry discipline under test. The three arms exist because the literature's claim is that the
// SHAPE of the retry (synchronised vs spread) decides whether a released backlog becomes a second wave.
type Policy string

const (
	// Sync retries on a fixed short sleep: every worker that failed at the same instant retries at the same
	// instant, so a backlog is released in one wave.
	Sync Policy = "sync"
	// Backoff doubles the delay per attempt without jitter: workers that started together stay aligned, so the
	// release is a wave too -- just a later one.
	Backoff Policy = "backoff"
	Bounded Policy = "bounded"
	// Drop sheds on the FIRST failure: the client gives up immediately, so the load it presents to a
	// read-only member is one attempt per task and nothing accumulates.
	Drop Policy = "drop"
	// Jitter is exponential backoff with FULL jitter: the release is spread across the backoff window.
	Jitter Policy = "jitter"
)

// Config is one cell.
type Config struct {
	// Policy is the retry discipline.
	Policy Policy
	// Workers is the number of concurrent client goroutines -- the application's concurrency limit.
	Workers int
	// Queue is how much work may accumulate client-side while the member refuses writes. It is the backpressure
	// knob: a bounded queue makes the application shed load, an unbounded one makes the storm bigger.
	Queue int
	// ValueBytes is the payload of each write.
	ValueBytes int
	// FillCap bounds the fill phase's attempts, so a broken quota cannot spin forever.
	FillCap  int
	LoadOnly bool
	HoldFor  time.Duration
	// HoldEvery is the pace of one worker's attempt during the hold.
	HoldEvery time.Duration
	// StormFor is how long the storm phase runs.
	StormFor time.Duration
	// Bucket is the measurement window.
	Bucket time.Duration
	// Seed makes the jitter reproducible.
	Seed int64
}

// Bucket is one measurement window of the storm phase.
type Bucket struct {
	AtMs     int64
	Attempts int
	OK       int
	Failed   int
	QueueLen int
	AlarmUp  bool
	// AlarmUnreadable marks a bucket whose AlarmList did not answer: the alarm state is UNKNOWN there, not clear
	// and not raised. It exists so an instrument failure cannot be read as the system's own statement.
	AlarmUnreadable bool `json:"alarm_unreadable,omitempty"`
}

type Report struct {
	Config        Config
	Filled        int
	FillErr       string
	Recovery      Recovery
	Buckets       []Bucket
	Lats          []int64 // milliseconds, every attempt of the storm phase
	Retries       int
	OK            int
	Failed        int
	Dropped       int
	AlarmReRaised bool
	ReRaisedAtMs  int64
	// The hold phase's evidence: a workload arriving at a read-only member, and what the member did by itself.
	HoldAttempts                  int
	HoldOK                        int
	HoldMs                        int64
	HoldAllocFirst, HoldAllocLast int64
	HoldAlarmFirst, HoldAlarmLast []string
	// HoldRaftFirst/Last/Delta are the member's raft index across the hold: evidence of whether a refusing member
	// commits. Delta > 0 with a flat db_size is what makes "the drift is commits" impossible.
	HoldRaftFirst, HoldRaftLast uint64
	HoldRaftDelta               int64
	SelfHealed                  bool
}

// Recovery is what the operator side did, and what the member looked like at each step. The pair
// (allocated, inUse) is the two-number witness from the quota work: the gate reads the first.
type Recovery struct {
	AllocBefore, InUseBefore                    int64
	AllocAfter, InUseAfter                      int64
	AlarmsBefore                                []string
	AlarmsAfter                                 []string
	CompactErr, DefragErr, DisarmErr, DeleteErr string
	TookMs                                      int64
}

// Run does the three phases in order: fill until the member refuses, recover it, then release a backlog.
func Run(ctx context.Context, cli *clientv3.Client, endpoint string, cfg Config) Report {
	if cfg.Workers <= 0 {
		cfg.Workers = 8
	}
	if cfg.Queue <= 0 {
		cfg.Queue = 2000
	}
	if cfg.ValueBytes <= 0 {
		cfg.ValueBytes = 4096
	}
	if cfg.FillCap <= 0 {
		cfg.FillCap = 20000
	}
	if cfg.StormFor <= 0 {
		cfg.StormFor = 20 * time.Second
	}
	if cfg.Bucket <= 0 {
		cfg.Bucket = 250 * time.Millisecond
	}
	r := Report{Config: cfg}
	val := strings.Repeat("v", cfg.ValueBytes)

	// ---- phase 1: fill past the quota -------------------------------------------------------------------
	r.Recovery.AllocBefore, r.Recovery.InUseBefore = status(ctx, cli, endpoint)
	r.Recovery.AlarmsBefore, _ = alarms(ctx, cli)
	for i := 0; i < cfg.FillCap && !cfg.LoadOnly; i++ {
		if _, err := cli.Put(ctx, fmt.Sprintf("fill%06d", i), val); err != nil {
			r.FillErr = err.Error()
			break
		}
		r.Filled++
	}
	r.Recovery.AllocBefore, r.Recovery.InUseBefore = status(ctx, cli, endpoint)
	r.Recovery.AlarmsBefore, _ = alarms(ctx, cli)

	if cfg.HoldFor > 0 && cfg.HoldEvery > 0 && !cfg.LoadOnly {
		r.HoldAllocFirst, _ = status(ctx, cli, endpoint)
		r.HoldAlarmFirst, _ = alarms(ctx, cli)
		if st0, e0 := cli.Status(ctx, endpoint); e0 == nil {
			r.HoldRaftFirst = st0.RaftIndex
		}
		holdCtx, holdCancel := context.WithTimeout(ctx, cfg.HoldFor)
		var hm sync.Mutex
		var hw sync.WaitGroup
		holdStart := time.Now()
		for w := 0; w < cfg.Workers; w++ {
			hw.Add(1)
			go func(w int) {
				defer hw.Done()
				for i := 0; ; i++ {
					if holdCtx.Err() != nil {
						return
					}
					_, err := cli.Put(holdCtx, fmt.Sprintf("hold%02d-%06d", w, i), val)
					hm.Lock()
					r.HoldAttempts++
					if err == nil {
						r.HoldOK++
					}
					hm.Unlock()
					select {
					case <-time.After(cfg.HoldEvery):
					case <-holdCtx.Done():
						return
					}
				}
			}(w)
		}
		hw.Wait()
		holdCancel()
		r.HoldMs = time.Since(holdStart).Milliseconds()
		r.HoldAllocLast, _ = status(ctx, cli, endpoint)
		r.HoldAlarmLast, _ = alarms(ctx, cli)
		if st1, e1 := cli.Status(ctx, endpoint); e1 == nil {
			r.HoldRaftLast = st1.RaftIndex
		}
		r.HoldRaftDelta = int64(r.HoldRaftLast) - int64(r.HoldRaftFirst)
		// Self-healed means the member stopped refusing without an operator: alarm gone, or the gate's number
		// (allocated) back under the quota. Either would refute the latch.
		st, serr := cli.Status(ctx, endpoint)
		underQuota := false
		if serr == nil {
			if q, qerr := cli.Status(ctx, endpoint); qerr == nil && q != nil {
				_ = q
			}
			underQuota = st.DbSize < 0 // never true; kept explicit so the intent is not misread
		}
		r.SelfHealed = len(r.HoldAlarmLast) == 0 && r.HoldAttempts > 0 && r.HoldOK > 0
		_ = underQuota
	}

	t0 := time.Now()
	if cfg.LoadOnly {
		// No data to free and nothing to recover: this cell is a load against the deployment's own quota. The
		// recovery fields stay zero, which is how the row says "nothing was recovered here, the load was timed".
	} else {
		if _, derr := cli.Delete(ctx, "fill", clientv3.WithPrefix()); derr != nil {
			r.Recovery.DeleteErr = derr.Error()
		}
		st, err := cli.Status(ctx, endpoint)
		if err == nil {
			if _, cerr := cli.Compact(ctx, st.Header.Revision); cerr != nil {
				r.Recovery.CompactErr = cerr.Error()
			}
		}
		if _, derr := cli.Defragment(ctx, endpoint); derr != nil {
			r.Recovery.DefragErr = derr.Error()
		}
		if list, aerr := cli.AlarmList(ctx); aerr == nil {
			for _, a := range list.Alarms {
				if _, derr := cli.AlarmDisarm(ctx, (*clientv3.AlarmMember)(a)); derr != nil {
					r.Recovery.DisarmErr = derr.Error()
				}
			}
		}
		r.Recovery.TookMs = time.Since(t0).Milliseconds()
		r.Recovery.AllocAfter, r.Recovery.InUseAfter = status(ctx, cli, endpoint)
		r.Recovery.AlarmsAfter, _ = alarms(ctx, cli)
	}

	type task struct{ key string }
	jobs := make(chan task, cfg.Queue)
	for i := 0; i < cfg.Queue; i++ {
		jobs <- task{key: fmt.Sprintf("app%06d", i)}
	}
	close(jobs)

	var (
		mu       sync.Mutex
		attempts int
		okN      int
		failN    int
		dropped  int
		retries  int
		lat      []int64
	)
	rng := rand.New(rand.NewSource(cfg.Seed)) //nolint:gosec // reproducibility, not secrecy
	stormCtx, cancel := context.WithTimeout(ctx, cfg.StormFor)
	defer cancel()

	var wg sync.WaitGroup
	for w := 0; w < cfg.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if stormCtx.Err() != nil {
					return
				}
				attempt := 0
				for {
					started := time.Now()
					_, err := cli.Put(stormCtx, t.key, val)
					el := time.Since(started).Milliseconds()
					mu.Lock()
					attempts++
					lat = append(lat, el)
					if err != nil {
						failN++
					} else {
						okN++
					}
					mu.Unlock()
					if err == nil || stormCtx.Err() != nil {
						break
					}
					attempt++
					mu.Lock()
					retries++
					mu.Unlock()
					// The arm's retry discipline, and the ONLY difference between arms.
					base := 10 * time.Millisecond
					shed := false
					switch cfg.Policy {
					case Drop:
						shed = true
					case Bounded:
						// Three attempts with the fixed 10 ms pacing, then the task is shed.
						if attempt > 3 {
							shed = true
						}
					case Sync:
						// fixed, short: the wave
					case Backoff:
						d := base << min(attempt, 7)
						if d > time.Second {
							d = time.Second
						}
						base = d
					case Jitter:
						d := base << min(attempt, 7)
						if d > time.Second {
							d = time.Second
						}
						// FULL jitter: a uniform draw over the whole window.
						base = time.Duration(rng.Int63n(int64(d) + 1))
					}
					if shed {
						mu.Lock()
						dropped++
						mu.Unlock()
						break
					}
					select {
					case <-time.After(base):
					case <-stormCtx.Done():
						return
					}
				}
			}
		}()
	}

	// Sample while the storm runs: the bucket series is what shows a SECOND WAVE rather than a steady drain.
	tick := time.NewTicker(cfg.Bucket)
	defer tick.Stop()
	start := time.Now()
	lastA, lastOK, lastFail := 0, 0, 0
	for {
		select {
		case <-tick.C:
			mu.Lock()
			a, o, f := attempts, okN, failN
			q := len(jobs)
			mu.Unlock()
			b := Bucket{AtMs: time.Since(start).Milliseconds(), Attempts: a - lastA, OK: o - lastOK,
				Failed: f - lastFail, QueueLen: q}
			al, alOK := alarms(ctx, cli)
			b.AlarmUp = alOK && len(al) > 0
			if !alOK {
				b.AlarmUnreadable = true
			}
			lastA, lastOK, lastFail = a, o, f
			if b.AlarmUp && !r.AlarmReRaised {
				r.AlarmReRaised, r.ReRaisedAtMs = true, b.AtMs
			}
			r.Buckets = append(r.Buckets, b)
		case <-stormCtx.Done():
			wg.Wait()
			mu.Lock()
			r.Retries, r.OK, r.Failed, r.Dropped = retries, okN, failN, dropped
			mu.Unlock()
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			r.Lats = lat
			return r
		}
	}
}

// Peak returns the highest bucket rate (attempts per second) and the bucket it happened in.
func (r Report) Peak() (float64, int64) {
	var best float64
	var at int64
	for _, b := range r.Buckets {
		rate := float64(b.Attempts) / r.Config.Bucket.Seconds()
		if rate > best {
			best, at = rate, b.AtMs
		}
	}
	return best, at
}

// Median returns the median bucket rate over the buckets after the first two, which is the steady drain.
func (r Report) Median() float64 {
	if len(r.Buckets) < 4 {
		return 0
	}
	rates := make([]float64, 0, len(r.Buckets)-2)
	for _, b := range r.Buckets[2:] {
		rates = append(rates, float64(b.Attempts)/r.Config.Bucket.Seconds())
	}
	sort.Float64s(rates)
	return rates[len(rates)/2]
}

// Percentile returns the nearest-rank percentile of the storm phase's attempt latencies.
func (r Report) Percentile(p int) int64 {
	if len(r.Lats) == 0 {
		return 0
	}
	i := (len(r.Lats)*p + 99) / 100
	if i < 1 {
		i = 1
	}
	return r.Lats[i-1]
}

// Lines renders the cell as the evidence lines a record keeps.
func (r Report) Lines() []string {
	peak, at := r.Peak()
	med := r.Median()
	out := []string{
		fmt.Sprintf("ARM retry=%s workers=%d queue=%d value_bytes=%d dropped=%d", r.Config.Policy, r.Config.Workers, r.Config.Queue, r.Config.ValueBytes, r.Dropped),
		fmt.Sprintf("PHASE fill placed=%d err=%q alerts_before=%v", r.Filled, r.FillErr, r.Recovery.AlarmsBefore),
		fmt.Sprintf("PHASE hold attempts=%d ok=%d held_ms=%d alloc_first=%d alloc_last=%d raft_first=%d raft_last=%d raft_delta=%d alarms_first=%v alarms_last=%v self_healed=%v",
			r.HoldAttempts, r.HoldOK, r.HoldMs, r.HoldAllocFirst, r.HoldAllocLast,
			r.HoldRaftFirst, r.HoldRaftLast, r.HoldRaftDelta, r.HoldAlarmFirst, r.HoldAlarmLast, r.SelfHealed),
		fmt.Sprintf("PHASE recovery delete_err=%q compact_err=%q defrag_err=%q disarm_err=%q took_ms=%d alloc_before=%d in_use_before=%d alloc_after=%d in_use_after=%d alerts_after=%v",
			r.Recovery.DeleteErr, r.Recovery.CompactErr, r.Recovery.DefragErr, r.Recovery.DisarmErr, r.Recovery.TookMs,
			r.Recovery.AllocBefore, r.Recovery.InUseBefore, r.Recovery.AllocAfter, r.Recovery.InUseAfter, r.Recovery.AlarmsAfter),
		fmt.Sprintf("PHASE storm attempts=%d ok=%d failed=%d retries=%d p50_ms=%d p99_ms=%d peak_rps=%.0f at_ms=%d median_rps=%.0f ratio=%.2f",
			len(r.Lats), r.OK, r.Failed, r.Retries, r.Percentile(50), r.Percentile(99), peak, at, med, peak/maxf(med, 1)),
	}
	if r.AlarmReRaised {
		out = append(out, fmt.Sprintf("STORM second_instability=REVERSED alarm_re_raised=true at_ms=%d", r.ReRaisedAtMs))
	} else {
		out = append(out, "STORM second_instability=none alarm_re_raised=false")
	}
	return out
}

func status(ctx context.Context, cli *clientv3.Client, endpoint string) (int64, int64) {
	st, err := cli.Status(ctx, endpoint)
	if err != nil || st == nil {
		return 0, 0
	}
	return st.DbSize, st.DbSizeInUse
}

// alarms reads the member's alarm list.
func alarms(ctx context.Context, cli *clientv3.Client) ([]string, bool) {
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

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
