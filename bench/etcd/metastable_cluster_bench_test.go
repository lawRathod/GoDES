package etcd

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/runner"
)

type clusterWorld struct {
	QuotaBytes      int    `json:"quota_bytes"`
	ValueBytes      int    `json:"value_bytes"`
	Rate            int    `json:"rate"`
	Keys            int    `json:"keys"`
	Workers         int    `json:"workers"`
	OperatorDelayMs int    `json:"operator_delay_ms"`
	PollMs          int    `json:"poll_ms"`
	RetryMs         int    `json:"retry_ms"`
	HorizonMs       int    `json:"horizon_ms"`
	BurstWrites     int    `json:"burst_writes"`
	BurstAtMs       int    `json:"burst_at_ms"`
	BurstWindowMs   int    `json:"burst_window_ms"`
	QueueCap        int    `json:"queue_cap"`
	Arm             string `json:"arm"`     // retryall | drop | backoff
	Order           string `json:"order"`   // followers-first | leader-first
	Arrival         string `json:"arrival"` // "" (const) | exp
	// Partial is the number of members the operator defrags before disarming (0 = all of them). 2 of 3 is
	// the brief's partial-recovery arm.
	Partial int `json:"partial_defrags"`
	// The three pinned timing knobs plus the retention the no-trigger control needs: brief 01 §2.1's world,
	// stated literally because a drawn election timeout or snapshot count is a different world (brief 01b V1).
	AutoCompact   string `json:"auto_compact"`
	TickMs        int    `json:"tick_ms"`
	ElectionMs    int    `json:"election_ms"`
	SnapshotCount int    `json:"snapshot_count"`
	pinErr        string
}

func clusterWorldFromEnv() clusterWorld {
	w := clusterWorld{
		QuotaBytes:      1900000,
		ValueBytes:      4096,
		Rate:            12,
		Keys:            200,
		Workers:         8,
		OperatorDelayMs: 1000,
		PollMs:          10000,
		RetryMs:         250,
		HorizonMs:       1000000,
		QueueCap:        4096,
		Arm:             "retryall",
		Order:           "followers-first",
		Arrival:         "exp",
		AutoCompact:     "1s",
		TickMs:          100,
		ElectionMs:      4000,
		SnapshotCount:   10000,
	}
	w.QuotaBytes = envInt("DST_QUOTA", w.QuotaBytes)
	w.Rate = envInt("DST_RATE", w.Rate)
	w.Keys = envInt("DST_KEYS", w.Keys)
	w.Workers = envInt("DST_WORKERS", w.Workers)
	w.HorizonMs = envInt("DST_HORIZON_MS", w.HorizonMs)
	w.QueueCap = envInt("DST_QUEUE_CAP", w.QueueCap)
	w.BurstWrites = envInt("DST_BURST_WRITES", 0)
	w.BurstAtMs = envInt("DST_BURST_AT_MS", 0)
	w.BurstWindowMs = envInt("DST_BURST_WINDOW_MS", 0)
	w.Partial = envInt("DST_PARTIAL", 0)
	if v := os.Getenv("DST_AUTOCOMPACT"); v != "" {
		w.AutoCompact = v
	}
	if v := os.Getenv("DST_RETRY"); v != "" {
		w.Arm = v
	}
	if v := os.Getenv("DST_ORDER"); v != "" {
		w.Order = v
	}
	if v := os.Getenv("DST_ARRIVAL"); v != "" {
		w.Arrival = v
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.pinErr = err.Error()
	}
	if w.Workers < 1 {
		w.Workers = 1
	}
	if w.Rate < 1 {
		w.Rate = 1
	}
	if w.Order != "leader-first" {
		w.Order = "followers-first"
	}
	return w
}

func (w clusterWorld) String() string {
	return fmt.Sprintf("members=3 quota_bytes=%d value_bytes=%d rate=%d keys=%d workers=%d operator_delay_ms=%d poll_ms=%d retry_ms=%d horizon_ms=%d burst=%d@%dms/%dms queue_cap=%d arm=%s order=%s arrival=%s partial_defrags=%d autocompact=%s tick_ms=%d election_ms=%d snapshot_count=%d",
		w.QuotaBytes, w.ValueBytes, w.Rate, w.Keys, w.Workers, w.OperatorDelayMs, w.PollMs, w.RetryMs,
		w.HorizonMs, w.BurstWrites, w.BurstAtMs, w.BurstWindowMs, w.QueueCap, w.Arm, w.Order, w.Arrival, w.Partial,
		w.AutoCompact, w.TickMs, w.ElectionMs, w.SnapshotCount)
}

type clusterSecond struct {
	AtMs              int64
	DB, InUse         [3]int64
	Alarm             [3]bool
	Term, Applied     [3]uint64
	LeaderIdx         int // -1 when the members disagree
	Backlog           int64
	Accepted, Refused int64
	Episodes          int
	Raiser            int // member index with the largest file while an alarm is up, -1 when none
}

type clusterDefrag struct {
	Member     int    `json:"member"`
	StartMs    int64  `json:"start_ms"`
	EndMs      int64  `json:"end_ms"`
	FileBef    int64  `json:"file_before"`
	FileAft    int64  `json:"file_after"`
	AppliedBef uint64 `json:"applied_before"`
	AppliedAft uint64 `json:"applied_after"`
	Err        string `json:"err,omitempty"`
}

type clusterEpisode struct {
	AlarmMs      int64           `json:"alarm_ms"`
	Raiser       int             `json:"raiser"`
	RaiserFile   int64           `json:"raiser_file"`
	BacklogStart int64           `json:"backlog_at_alarm"`
	ReactionMs   int64           `json:"reaction_ms"`
	CompactMs    int64           `json:"compact_ms"`
	CompactErr   string          `json:"compact_err,omitempty"`
	Defrags      []clusterDefrag `json:"defrags"`
	DisarmMs     int64           `json:"disarm_ms"`
	DisarmErr    string          `json:"disarm_err,omitempty"`
	Headroom     [3]int64        `json:"headroom_after"`
	HeadroomMin  int64           `json:"headroom_min"`
	BacklogEnd   int64           `json:"backlog_at_disarm"`
	TookMs       int64           `json:"took_ms"`
	Partial      bool            `json:"partial,omitempty"`
	Undefragged  int             `json:"undefragged_member,omitempty"`
}

type clusterState struct {
	world clusterWorld
	mu    sync.Mutex

	accepted, refused, dropped atomic.Int64
	inflight                   atomic.Int64
	jobs                       chan int
	shed                       atomic.Int64

	secs     []clusterSecond
	episodes []clusterEpisode
	// latchRaises/Drops are the cluster-wide rising and falling edges of the alarm, as the sampler saw them.
	latchRaises []int64
	latchDrops  []int64
	leaderFlips int
	// undefragged* is the partial-recovery arm's reading: whether the member the operator skipped raised
	// the alarm again, and when.
	undefraggedRaised   bool
	undefraggedRaisedAt int64

	runDir string
}

type clusterSystem struct {
	members  []*clusterMember
	cfg      clusterWorld
	st       *clusterState
	runStart time.Time
	samples  []runner.Sample
}

func TestMetastableCluster(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "metastable-cluster" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=metastable-cluster (brief 03, Q2)")
	}
	w := clusterWorldFromEnv()
	if w.pinErr != "" {
		t.Fatalf("%s", w.pinErr)
	}
	runner.Run(t, runner.Bench[*clusterSystem]{
		Name:        "etcd",
		Exp:         fmt.Sprintf("metastable-cluster-%s-r%d-%s%s", w.Arm, w.Rate, w.Order, clusterTag(w)),
		Seeds:       []int64{1},
		Budget:      25 * time.Minute,
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		// Three embedded members per bubble: one bubble per process, so the determinism repeat is a fresh
		// process (which is also what brief 03's Stage-0 item 3 asks for).
		OneBubblePerProcess: true,
		Settle:              500 * time.Millisecond,
		Horizon:             time.Duration(w.HorizonMs) * time.Millisecond,
		Build: func(rt *testing.T, e runner.Env) (*clusterSystem, error) {
			members := buildCluster(rt, clusterCfg{
				N: 3, QuotaBytes: int64(w.QuotaBytes), AutoCompact: w.AutoCompact,
				TickMs: w.TickMs, ElectionMs: w.ElectionMs, SnapshotCount: w.SnapshotCount,
				Dirs: func(name string) (string, error) { return e.Mount(name) },
			})
			st := &clusterState{world: w, jobs: make(chan int, w.QueueCap), runDir: e.RunDir}
			s := &clusterSystem{members: members, cfg: w, st: st, runStart: time.Now()}
			return s, nil
		},
		Drive:    func(rt *testing.T, s *clusterSystem) error { return s.Drive() },
		Checks:   func(s *clusterSystem) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *clusterSystem) { s.Stop() },
		Details:  func(s *clusterSystem) any { return s.Report() },
		World:    func(seed int64) any { return w },
		Describe: func(s *clusterSystem) string { return fmt.Sprintf("%d members, %s", len(s.members), s.cfg.Arm) },
		Envelope: func(s *clusterSystem) string { return s.Envelope() },
		Samples:  func(s *clusterSystem) []runner.Sample { return s.samples },
		Units:    clusterUnits(),
		Deadlines: func(s *clusterSystem) map[string]int {
			return map[string]int{"poll": s.cfg.PollMs, "horizon": s.cfg.HorizonMs, "sample": 1000, "retry": s.cfg.RetryMs}
		},
	})
}

// clusterTag puts the trigger, the partial arm and a bounded queue into the run's path, so two cells that
// differ only there cannot share a directory (the skip-if-present lesson from brief 02).
func clusterTag(w clusterWorld) string {
	out := ""
	if w.BurstWrites > 0 && w.BurstAtMs > 0 {
		out += fmt.Sprintf("-burst%d@%dms", w.BurstWrites, w.BurstAtMs)
	}
	if w.Partial > 0 {
		out += fmt.Sprintf("-partial%d", w.Partial)
	}
	out += fmt.Sprintf("-cap%d-poll%dms", w.QueueCap, w.PollMs)
	return out
}

func clusterUnits() map[string]string {
	u := map[string]string{
		"backlog":  "count",
		"accepted": "count",
		"refused":  "count",
		"leader":   "index",
		"raiser":   "index",
	}
	for i := 0; i < 3; i++ {
		u[fmt.Sprintf("m%d_db_size", i)] = "bytes"
		u[fmt.Sprintf("m%d_db_in_use", i)] = "bytes"
		u[fmt.Sprintf("m%d_alarm", i)] = "0/1"
		u[fmt.Sprintf("m%d_term", i)] = "count"
		u[fmt.Sprintf("m%d_applied", i)] = "count"
	}
	return u
}

// at is the run's virtual clock in ms, the same origin the runner zeroes the bubble at.
func (s *clusterSystem) at() int64 { return int64(time.Since(s.runStart).Milliseconds()) }

// leaderIdx names the member the cluster agrees leads, from the members' own status. -1 when they disagree.
func (s *clusterSystem) leaderIdx() int {
	var id uint64
	for _, m := range s.members {
		if st := m.status(); st != nil && st.Leader != 0 {
			id = st.Leader
			break
		}
	}
	if id == 0 {
		return -1
	}
	for i, m := range s.members {
		if m.e != nil && uint64(m.e.Server.MemberID()) == id {
			return i
		}
	}
	return -1
}

// order returns the defrag order as member indices: followers in index order, leader last (or first).
func (s *clusterSystem) order(lead int, n int) []int {
	out := make([]int, 0, n)
	if s.cfg.Order == "leader-first" {
		if lead >= 0 && lead < n {
			out = append(out, lead)
		}
		for i := 0; i < n; i++ {
			if i == lead || i >= n {
				continue
			}
			out = append(out, i)
		}
		return out
	}
	for i := 0; i < n; i++ {
		if i != lead && i < n {
			out = append(out, i)
		}
	}
	if lead >= 0 && lead < n {
		out = append(out, lead)
	}
	return out
}

func (s *clusterSystem) Drive() error {
	ctx := context.Background()
	w, st := s.cfg, s.st
	val := strings.Repeat("v", w.ValueBytes)
	horizon := time.Duration(w.HorizonMs) * time.Millisecond
	n := len(s.members)

	// ---- the operator: poll P, react, compact → defrag each member in the declared order → disarm --------
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	var remediating atomic.Bool
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(time.Duration(w.PollMs) * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-tick.C:
				// The alarm is CLUSTER-WIDE: any member reporting one is the trigger. It is read off the
				// members' own endpoints, so "which member raised it" is answerable per member.
				raised := -1
				for i, m := range s.members {
					if list, err := m.cli.AlarmList(ctx); err == nil && len(list.Alarms) > 0 && raised < 0 {
						raised = i
					}
				}
				if raised < 0 {
					continue
				}
				if !remediating.CompareAndSwap(false, true) {
					continue
				}
				go func() {
					defer remediating.Store(false)
					start := s.at()
					ep := clusterEpisode{AlarmMs: start, Raiser: raised}
					// Which member's file raised it: the alarm is cluster-wide, the CAUSE is the largest file.
					for i, m := range s.members {
						if stt := m.status(); stt != nil && stt.DbSize > ep.RaiserFile {
							ep.Raiser, ep.RaiserFile = i, stt.DbSize
						}
					}
					ep.BacklogStart = s.backlog()
					time.Sleep(time.Duration(w.OperatorDelayMs) * time.Millisecond)
					ep.ReactionMs = s.at() - start
					// Compaction is replicated, so one call covers every member; it is issued once, on the
					// leader's endpoint when it is known.
					lead := s.leaderIdx()
					cstep := s.at()
					if lead >= 0 && lead < n {
						if r, err := s.members[lead].cli.Status(ctx, s.members[lead].client); err == nil {
							if _, cerr := s.members[lead].cli.Compact(ctx, r.Header.Revision); cerr != nil {
								ep.CompactErr = cerr.Error()
							}
						}
					}
					ep.CompactMs = s.at() - cstep
					order := s.order(lead, n)
					if w.Partial > 0 && w.Partial < len(order) {
						ep.Partial = true
						ep.Undefragged = order[len(order)-1]
						order = order[:w.Partial]
					}
					for _, i := range order {
						d := clusterDefrag{Member: i, StartMs: s.at()}
						if bef := s.members[i].status(); bef != nil {
							d.FileBef, d.AppliedBef = bef.DbSize, bef.RaftAppliedIndex
						}
						if _, derr := s.members[i].cli.Defragment(ctx, s.members[i].client); derr != nil {
							d.Err = derr.Error()
						}
						d.EndMs = s.at()
						if aft := s.members[i].status(); aft != nil {
							d.FileAft, d.AppliedAft = aft.DbSize, aft.RaftAppliedIndex
						}
						ep.Defrags = append(ep.Defrags, d)
					}
					// Disarm EACH member's own alarm: a disarm is per member, and the member that was not
					// defragged is the one expected to raise it again.
					dstep := s.at()
					for _, m := range s.members {
						list, err := m.cli.AlarmList(ctx)
						if err != nil {
							continue
						}
						for _, a := range list.Alarms {
							if _, derr := m.cli.AlarmDisarm(ctx, (*clientv3.AlarmMember)(a)); derr != nil {
								ep.DisarmErr = derr.Error()
							}
						}
					}
					ep.DisarmMs = s.at() - dstep
					for i, m := range s.members {
						if stt := m.status(); stt != nil {
							ep.Headroom[i] = int64(w.QuotaBytes) - stt.DbSize
						}
					}
					ep.HeadroomMin = ep.Headroom[0]
					for i := 1; i < n; i++ {
						if ep.Headroom[i] < ep.HeadroomMin {
							ep.HeadroomMin = ep.Headroom[i]
						}
					}
					ep.BacklogEnd = s.backlog()
					ep.TookMs = s.at() - start
					st.mu.Lock()
					st.episodes = append(st.episodes, ep)
					st.mu.Unlock()
				}()
			}
		}
	}()
	defer func() { close(stopWatch); <-watchDone }()

	// ---- the client: ONE queue (cap = world.QueueCap, overflow is a void cell), writes spread over all
	// three client endpoints ---------------------------------------------------------------------------
	stopLoad := make(chan struct{})
	var wg sync.WaitGroup
	var seq atomic.Int64
	var epCounter atomic.Int64

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(st.jobs) // the ONE close: the workers drain and exit
		pace, stopPace := arrivalPace(w.Arrival, time.Duration(float64(time.Second)/float64(w.Rate)), 1, time.Duration(w.HorizonMs)*time.Millisecond)
		defer stopPace()
		for {
			select {
			case <-stopLoad:
				return
			case <-pace:
			}
			select {
			case st.jobs <- int(seq.Add(1) % int64(w.Keys)):
			default:
				st.shed.Add(1) // the cap was reached: the cell is void, and says so (backlog_cap_not_reached)
			}
		}
	}()
	for i := 0; i < w.Workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(i) + 1))
			for key := range st.jobs {
				st.inflight.Add(1)
				attempts := 0
			attemptLoop:
				for {
					select {
					case <-stopLoad:
						st.inflight.Add(-1)
						return
					default:
					}
					// Spread the writes: each attempt goes to the next client endpoint in turn, so a cell
					// exercises all three members' client paths rather than one.
					m := s.members[int(epCounter.Add(1))%len(s.members)]
					_, err := m.cli.Put(ctx, fmt.Sprintf("m%06d", key), val)
					if err == nil {
						st.accepted.Add(1)
						break
					}
					st.refused.Add(1)
					attempts++
					switch w.Arm {
					case "drop":
						st.dropped.Add(1)
						break attemptLoop
					}
					delay := time.Duration(w.RetryMs) * time.Millisecond
					if w.Arm == "backoff" {
						delay = time.Duration(w.RetryMs) * time.Millisecond << min(attempts-1, 6)
						if delay > 10*time.Second {
							delay = 10 * time.Second
						}
						delay = time.Duration(rng.Int63n(int64(delay) + 1))
					}
					select {
					case <-stopLoad:
						st.inflight.Add(-1)
						return
					case <-time.After(delay):
					}
				}
				st.inflight.Add(-1)
			}
		}(i)
	}

	// ---- the transient trigger (T1): X extra writes spread over W, into the same queue ------------------
	if w.BurstWrites > 0 && w.BurstAtMs > 0 {
		go func() {
			for s.at() < int64(w.BurstAtMs) {
				time.Sleep(20 * time.Millisecond)
			}
			gap := time.Duration(max64(int64(w.BurstWindowMs), 1)) * time.Millisecond / time.Duration(w.BurstWrites)
			for j := 0; j < w.BurstWrites; j++ {
				select {
				case st.jobs <- int(seq.Add(1) % int64(w.Keys)):
				default:
					st.shed.Add(1)
				}
				time.Sleep(gap)
			}
		}()
	}

	// ---- the sampler: 1 s, every member's own status, the cluster's alarm, and the client's gauges ------
	lastAlarm := false
	lastLead := -2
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
				sec := clusterSecond{AtMs: s.at(), LeaderIdx: s.leaderIdx(), Raiser: -1}
				sec.Backlog = s.backlog()
				sec.Accepted, sec.Refused = st.accepted.Load(), st.refused.Load()
				anyAlarm := false
				maxFile := int64(-1)
				for i, m := range s.members {
					stt := m.status()
					if stt == nil {
						continue
					}
					sec.DB[i], sec.InUse[i] = stt.DbSize, stt.DbSizeInUse
					sec.Term[i], sec.Applied[i] = stt.RaftTerm, stt.RaftAppliedIndex
					if list, err := m.cli.AlarmList(ctx); err == nil && len(list.Alarms) > 0 {
						sec.Alarm[i] = true
						anyAlarm = true
					}
					if sec.Alarm[i] && stt.DbSize > maxFile {
						maxFile, sec.Raiser = stt.DbSize, i
					}
				}
				st.mu.Lock()
				sec.Episodes = len(st.episodes)
				// Partial-recovery arm: the member the operator skipped is expected to raise the alarm again
				// once the disarm lets its own file be judged. Record the first second it does.
				if len(st.episodes) > 0 && w.Partial > 0 && anyAlarm && !st.undefraggedRaised {
					last := st.episodes[len(st.episodes)-1]
					if last.Partial && sec.AtMs > last.AlarmMs+last.TookMs && sec.Raiser == last.Undefragged {
						st.undefraggedRaised, st.undefraggedRaisedAt = true, sec.AtMs
					}
				}
				if anyAlarm && !lastAlarm {
					st.latchRaises = append(st.latchRaises, sec.AtMs)
				}
				if !anyAlarm && lastAlarm {
					st.latchDrops = append(st.latchDrops, sec.AtMs)
				}
				if sec.LeaderIdx != lastLead && lastLead != -2 {
					st.leaderFlips++
				}
				st.secs = append(st.secs, sec)
				st.mu.Unlock()

				vals := map[string]float64{
					"backlog":  float64(sec.Backlog),
					"accepted": float64(sec.Accepted - lastAccepted),
					"refused":  float64(sec.Refused - lastRefused),
					"leader":   float64(sec.LeaderIdx),
					"raiser":   float64(sec.Raiser),
				}
				for i := 0; i < len(s.members); i++ {
					vals[fmt.Sprintf("m%d_db_size", i)] = float64(sec.DB[i])
					vals[fmt.Sprintf("m%d_db_in_use", i)] = float64(sec.InUse[i])
					vals[fmt.Sprintf("m%d_alarm", i)] = boolF(sec.Alarm[i])
					vals[fmt.Sprintf("m%d_term", i)] = float64(sec.Term[i])
					vals[fmt.Sprintf("m%d_applied", i)] = float64(sec.Applied[i])
				}
				s.samples = append(s.samples, runner.Sample{AtMs: sec.AtMs, Values: vals})
				lastAlarm, lastLead = anyAlarm, sec.LeaderIdx
				lastAccepted, lastRefused = sec.Accepted, sec.Refused
			}
		}
	}()

	time.Sleep(horizon - 2*time.Second) // virtual
	close(stopLoad)
	wg.Wait()
	close(stopSampler)
	<-samplerDone
	s.writeCSV()
	return nil
}

func (s *clusterSystem) backlog() int64 {
	return int64(len(s.st.jobs)) + s.st.inflight.Load()
}

func (s *clusterSystem) writeCSV() {
	if s.st.runDir == "" {
		return
	}
	f, err := os.Create(s.st.runDir + "/cluster.csv")
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, "at_ms,m0_db_size,m1_db_size,m2_db_size,m0_in_use,m1_in_use,m2_in_use,m0_alarm,m1_alarm,m2_alarm,leader,raiser,backlog,accepted,refused,episodes")
	for _, x := range s.st.secs {
		fmt.Fprintf(f, "%d,%d,%d,%d,%d,%d,%d,%t,%t,%t,%d,%d,%d,%d,%d,%d\n",
			x.AtMs, x.DB[0], x.DB[1], x.DB[2], x.InUse[0], x.InUse[1], x.InUse[2],
			x.Alarm[0], x.Alarm[1], x.Alarm[2], x.LeaderIdx, x.Raiser, x.Backlog, x.Accepted, x.Refused, x.Episodes)
	}
}

func (s *clusterSystem) Stop() {
	for _, m := range s.members {
		m.stop()
	}
}

func (s *clusterSystem) Report() map[string]any {
	w := s.cfg
	duty := s.alarmDuty(300_000)
	sl := s.slopeLast(20)
	var lastSec clusterSecond
	if len(s.st.secs) > 0 {
		lastSec = s.st.secs[len(s.st.secs)-1]
	}
	return map[string]any{
		"world":              w.String(),
		"arm":                w.Arm,
		"order":              w.Order,
		"rate":               w.Rate,
		"horizon_ms":         w.HorizonMs,
		"queue_cap":          w.QueueCap,
		"shed":               s.st.shed.Load(),
		"dropped":            s.st.dropped.Load(),
		"accepted":           s.st.accepted.Load(),
		"refused":            s.st.refused.Load(),
		"backlog_end":        lastSec.Backlog,
		"episodes":           len(s.st.episodes),
		"alarm_duty_300s":    duty,
		"backlog_slope_20":   sl.slope,
		"backlog_slope_n":    sl.n,
		"latch_cycles":       len(s.st.latchRaises),
		"leader_changes":     s.st.leaderFlips,
		"db_final":           lastSec.DB[:],
		"in_use_final":       lastSec.InUse[:],
		"alarm_final":        lastSec.Alarm[:],
		"episode_log":        s.st.episodes,
		"undefragged_raised": s.st.undefraggedRaised,
		"b_per_member_cycle": s.bPerMember(),
	}
}

func (s *clusterSystem) bPerMember() map[string][]float64 {
	out := map[string][]float64{}
	eps := s.st.episodes
	for k := 1; k < len(eps); k++ {
		cur, prev := eps[k], eps[k-1]
		for i := 0; i < len(s.members); i++ {
			ca, pa := findDefrag(cur, i), findDefrag(prev, i)
			if ca == nil || pa == nil {
				continue
			}
			dap := ca.AppliedBef - pa.AppliedAft
			if dap == 0 {
				continue
			}
			key := fmt.Sprintf("m%d", i)
			out[key] = append(out[key], float64(ca.FileBef-pa.FileAft)/float64(dap))
		}
	}
	return out
}

func findDefrag(ep clusterEpisode, member int) *clusterDefrag {
	for i := range ep.Defrags {
		if ep.Defrags[i].Member == member {
			return &ep.Defrags[i]
		}
	}
	return nil
}

// alarmDuty is the fraction of the last windowMs in which ANY member had the alarm up.
func (s *clusterSystem) alarmDuty(windowMs int64) float64 {
	secs := s.st.secs
	if len(secs) == 0 {
		return 0
	}
	end := secs[len(secs)-1].AtMs
	from := end - windowMs
	n, up := 0, 0
	for _, x := range secs {
		if x.AtMs < from {
			continue
		}
		n++
		if x.Alarm[0] || x.Alarm[1] || x.Alarm[2] {
			up++
		}
	}
	if n == 0 {
		return 0
	}
	return float64(up) / float64(n)
}

type slope struct {
	slope float64
	n     int
}

// slopeLast is the least-squares slope of the post-disarm backlog over the last k episodes (D1's criterion).
func (s *clusterSystem) slopeLast(k int) slope {
	ep := s.st.episodes
	if len(ep) < 3 {
		return slope{}
	}
	if len(ep) < k {
		k = len(ep)
	}
	ep = ep[len(ep)-k:]
	var sx, sy, sxx, sxy float64
	for i, e := range ep {
		x, y := float64(i), float64(e.BacklogEnd)
		sx += x
		sy += y
		sxx += x * x
		sxy += x * y
	}
	n := float64(len(ep))
	den := n*sxx - sx*sx
	if den == 0 {
		return slope{n: len(ep)}
	}
	return slope{slope: (n*sxy - sx*sy) / den, n: len(ep)}
}

func (s *clusterSystem) Checks() []runner.Verdict {
	out := []runner.Verdict{}
	secs := s.st.secs
	if len(secs) < 12 {
		return append(out, runner.Verdict{Name: "state_outlasts_the_trigger", State: runner.Na,
			Detail: "fewer than 12 samples: the run is too short to classify"})
	}
	duty := s.alarmDuty(300_000)
	sl := s.slopeLast(20)
	last := secs[len(secs)-1]
	quietFor, eps := 0, 0
	var lastEp int64
	end := last.AtMs
	for i := len(secs) - 1; i >= 0; i-- {
		x := secs[i]
		if x.Alarm[0] || x.Alarm[1] || x.Alarm[2] {
			break
		}
		quietFor = int(end - x.AtMs + 1000)
	}
	eps = len(s.st.episodes)
	lastEp = int64(-1)
	if eps > 0 {
		e := s.st.episodes[eps-1]
		lastEp = e.AlarmMs + e.TookMs
	}
	recovered := quietFor >= 20_000 && last.Backlog <= 32 && (eps == 0 || end-lastEp >= 60_000)
	if recovered {
		out = append(out, runner.Verdict{Name: "state_outlasts_the_trigger", State: runner.Pass,
			Detail: fmt.Sprintf("recovered: alarm clear for %d ms at the horizon, backlog %d, last episode ended %d ms before it (%d episodes, %d latch cycles)",
				quietFor, last.Backlog, end-lastEp, eps, len(s.st.latchRaises))})
	} else {
		out = append(out, runner.Verdict{Name: "state_outlasts_the_trigger", State: runner.Fail,
			Detail: fmt.Sprintf("not recovered at the horizon: alarm clear for only %d ms, backlog %d, %d episodes (last ended %d ms ago), duty %.3f over the last 300 s, slope %.2f writes/cycle over the last %d",
				quietFor, last.Backlog, eps, end-lastEp, duty, sl.slope, sl.n)})
	}
	state, detail := runner.Pass, fmt.Sprintf("the %d-slot client queue never filled (%d shed)", s.cfg.QueueCap, s.st.shed.Load())
	if s.st.shed.Load() > 0 {
		state = runner.Fail
		detail = fmt.Sprintf("CELL INVALID: the %d-slot client queue filled and shed %d arrivals", s.cfg.QueueCap, s.st.shed.Load())
	}
	out = append(out, runner.Verdict{Name: "backlog_cap_not_reached", State: state, Detail: detail})
	if s.cfg.Partial > 0 {
		// The brief's partial-recovery arm: did the member the operator skipped raise the alarm again?
		if s.st.undefraggedRaised {
			out = append(out, runner.Verdict{Name: "partial_disarm_was_undone", State: runner.Pass,
				Detail: fmt.Sprintf("the undefragged member raised the alarm again at %d ms (%.1f s after the disarm)",
					s.st.undefraggedRaisedAt, float64(s.st.undefraggedRaisedAt)/1000)})
		} else {
			out = append(out, runner.Verdict{Name: "partial_disarm_was_undone", State: runner.Fail,
				Detail: "the undefragged member never raised the alarm again before the horizon"})
		}
	}
	return out
}

func (s *clusterSystem) Envelope() string {
	var last clusterSecond
	if len(s.st.secs) > 0 {
		last = s.st.secs[len(s.st.secs)-1]
	}
	return fmt.Sprintf("%s db_final=%d/%d/%d applied=%d/%d/%d episodes=%d leader_changes=%d loop=%d/%d/%d accepted=%d refused=%d",
		s.cfg.String(), last.DB[0], last.DB[1], last.DB[2], last.Applied[0], last.Applied[1], last.Applied[2],
		len(s.st.episodes), s.st.leaderFlips, last.DB[0], last.DB[1], last.DB[2],
		s.st.accepted.Load(), s.st.refused.Load())
}
