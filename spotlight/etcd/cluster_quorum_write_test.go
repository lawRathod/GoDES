package etcd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/net/seam"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestClusterOneWriteFromThirdMember(t *testing.T) {
	const (
		quota = 2 << 20 // 2 MiB
		key   = "quorum/one-write"
		value = "written through m2"
	)
	members := buildCluster(t, clusterCfg{N: 3, QuotaBytes: quota})
	defer func() {
		for _, m := range members {
			m.stop()
		}
	}()
	if len(members) != 3 {
		t.Fatalf("brought up %d members, want 3", len(members))
	}

	leader := waitLeader(t, members, 20*time.Second)
	if leader == nil {
		t.Fatalf("the three members never agreed on a leader")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// THE ONE WRITE, sent through the member that is not asked to answer it back afterwards.
	writer := members[2]
	put, err := writer.cli.Put(ctx, key, value)
	if err != nil {
		t.Fatalf("%s: the write was refused: %v", writer.name, err)
	}
	rev := put.Header.Revision

	// THE CHECK, asked of the two other members. A linearizable Get (clientv3's default) goes through the
	// leader, so a stale follower cannot pass it by answering from an old local revision.
	for _, m := range members[:2] {
		got, err := m.cli.Get(ctx, key)
		if err != nil {
			t.Errorf("%s: could not read %q: %v", m.name, key, err)
			continue
		}
		if len(got.Kvs) == 0 {
			t.Errorf("%s: %q is NOT available after the write through %s", m.name, key, writer.name)
			continue
		}
		if string(got.Kvs[0].Value) != value {
			t.Errorf("%s: %q = %q, want %q", m.name, key, got.Kvs[0].Value, value)
			continue
		}
		if got.Kvs[0].ModRevision != rev {
			t.Errorf("%s: %q has mod revision %d, the write returned %d", m.name, key, got.Kvs[0].ModRevision, rev)
			continue
		}
		fmt.Printf("QUORUM member=%s writer=%s key=%s revision=%d value=%q\n", m.name, writer.name, key, rev, value)
	}
	fmt.Printf("QUORUM leader=%s quota_bytes=%d members=3 writes=1\n", leader.name, quota)
}

func TestClusterPoissonFillRaisesNoSpace(t *testing.T) {
	const (
		quotaBase = 2 << 20 // member 0: etcd's 2 GiB default quota / 1024
		spreadPct = 30      // each member's quota is 30 % above the previous one
	)
	valueBytes := envInt("DST_VALUE_BYTES", 1536)
	horizonMs := int64(envInt("DST_HORIZON_S", 60)) * 1000
	// rate 0 = NO pacing: back-to-back writes, i.e. the write path's own speed. It is the control that says
	// whether the arrival process is what sets the load or whether the bubble's virtual clock is.
	rate := envInt("DST_RATE", 27) // arrivals/s; 27 = 10 * 4096/1536, the 4 KiB world's payload bytes/s
	// ONE seed feeds both draws: the seam's simulation (no faults here, so it is inert until an arm installs
	// them) and the arrival process. A run is reproducible from it, which is the property a seed sweep checks.
	seed := int64(envInt("DST_SEED", 1))
	keys := envInt("DST_KEYS", 0)
	// arrivalKind is the inter-arrival process (runner.Arrival): "exp" = Poisson, "const" = fixed cadence.
	arrivalKind := os.Getenv("DST_ARRIVAL")
	if arrivalKind == "" {
		arrivalKind = runner.ArrivalExp
	}
	// autoCompact is etcd's --auto-compaction-retention ("" = its default, off). The mode is always periodic.
	autoCompact := os.Getenv("DST_AUTOCOMPACT")

	quotas := make([]int64, 3)
	quotas[0] = quotaBase
	for i := 1; i < len(quotas); i++ {
		quotas[i] = quotas[i-1] * (100 + spreadPct) / 100
	}
	if spec := os.Getenv("DST_QUOTAS"); spec != "" {
		for i, field := range strings.Split(spec, ",") {
			if i >= len(quotas) {
				t.Fatalf("DST_QUOTAS=%q names more than %d members", spec, len(quotas))
			}
			n, err := strconv.ParseInt(strings.TrimSpace(field), 10, 64)
			if err != nil || n <= 0 {
				t.Fatalf("DST_QUOTAS=%q: %q is not a positive byte count", spec, field)
			}
			quotas[i] = n
		}
	}

	var (
		sent, accepted, refused int
		firstRefusalAtMs        int64
		firstRefusal            string
		firstPutSimMs           int64 = -1
		arrivalLine             string
		arrivalsSeen            int
		scheduled               int
		bootMs, fillMs          int64
		cpuMs                   int64
		raised                  = map[string][]string{}
		alarmSummary            []string
		probes                  []string
		readOK                  bool
		storedKeys              int64
	)
	wallStart := time.Now()

	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(seed, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("sim: %v", err)
		}
		start := time.Now() // VIRTUAL from here on
		reg, ok := seam.Install(sim, seam.Config{
			Clock: func() core.SimTime { return core.SimTime(time.Since(start).Milliseconds()) },
		})
		if !ok {
			t.Skip("no net seam in this build: run through scripts/bench.sh (needs -tags dstseam and the overlay)")
		}
		reg.DeclareLoopback()

		members := buildCluster(t, clusterCfg{N: 3, Quotas: quotas, AutoCompact: autoCompact})
		stopAll := func() {
			for _, m := range members {
				m.stop()
			}
			reg.Uninstall()
			_ = reg.Close()
			for i := 0; i < 20; i++ { // closing a member unwinds persistConn readers AND writers: several steps
				time.Sleep(10 * time.Millisecond) // virtual
				synctest.Wait()
			}
		}

		leader := waitLeader(t, members, 20*time.Second)
		if leader == nil {
			stopAll()
			t.Fatalf("the three members never agreed on a leader")
		}
		bootMs = time.Since(start).Milliseconds()

		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(horizonMs+30_000)*time.Millisecond)
		defer cancel()

		// The writes go through the THIRD member: a follower accepts, the leader commits, every member applies.
		writer := members[2]
		value := string(bytes.Repeat([]byte("x"), valueBytes))
		mean := time.Duration(0)
		if rate > 0 {
			mean = time.Duration(int64(time.Second/time.Duration(rate)) / int64(time.Millisecond) * int64(time.Millisecond))
			arrivalLine = runner.Arrival{Kind: arrivalKind, Mean: core.SimTime(mean.Milliseconds())}.String()
		} else {
			arrivalLine = "unpaced"
		}
		var pace <-chan time.Time
		stopPace := func() {}
		if rate > 0 {
			pace, stopPace = arrivalPace(arrivalKind, mean, seed, time.Duration(horizonMs)*time.Millisecond)
			defer stopPace()
			if sched, serr := (runner.Arrival{Kind: arrivalKind, Mean: core.SimTime(mean.Milliseconds())}).
				Schedule(core.SimTime(horizonMs), core.NewSubstreamRNG(uint64(seed), "arrival")); serr == nil {
				scheduled = len(sched) // what the world OFFERED, whatever the consumer managed to take
			}
		}

		fillStart := time.Now() // VIRTUAL
		cpuBefore := cpuMillis()
		deadline := time.After(time.Duration(horizonMs) * time.Millisecond)
		// Each arrival waits for its own instant (virtual: the run is in a bubble) and then offers one write.
	forArrivals:
		for rate > 0 {
			select {
			case <-deadline:
				break forArrivals
			case <-pace:
			}
			arrivalsSeen++
			sent++
			key := fmt.Sprintf("fill/%06d", sent)
			if keys > 0 {
				key = fmt.Sprintf("fill/%06d", sent%keys)
			}
			t0 := time.Now()
			_, err := writer.cli.Put(ctx, key, value)
			if err == nil && firstPutSimMs < 0 {
				firstPutSimMs = time.Since(t0).Milliseconds()
			}
			if err != nil {
				refused++
				if firstRefusal == "" {
					firstRefusalAtMs, firstRefusal = time.Since(fillStart).Milliseconds(), err.Error()
				}
				csvTrace(time.Since(fillStart).Milliseconds(), accepted, refused, sampledDB(members[0], sent))
				continue
			}
			accepted++
			csvTrace(time.Since(fillStart).Milliseconds(), accepted, refused, sampledDB(members[0], sent))
		}
		if rate <= 0 {
			// Unpaced: as many writes as the members take inside the horizon, still bounded by it.
			for time.Since(fillStart).Milliseconds() < horizonMs {
				arrivalsSeen++
				sent++
				key := fmt.Sprintf("fill/%06d", sent)
				if keys > 0 {
					key = fmt.Sprintf("fill/%06d", sent%keys)
				}
				if _, err := writer.cli.Put(ctx, key, value); err != nil {
					refused++
					if firstRefusal == "" {
						firstRefusalAtMs, firstRefusal = time.Since(fillStart).Milliseconds(), err.Error()
					}
					continue
				}
				accepted++
			}
		}
		fillMs = time.Since(fillStart).Milliseconds()
		cpuMs = cpuMillis() - cpuBefore

		type alarmKey struct {
			id  uint64
			typ string
		}
		idName := map[uint64]string{}
		for _, m := range members {
			idName[uint64(m.e.Server.MemberID())] = m.name
		}
		seen := map[alarmKey][]string{}
		for _, m := range members {
			list, err := m.cli.AlarmList(ctx)
			if err != nil {
				t.Errorf("%s: AlarmList: %v", m.name, err)
				continue
			}
			for _, a := range list.Alarms {
				k := alarmKey{a.MemberID, a.Alarm.String()}
				seen[k] = append(seen[k], m.name)
			}
		}
		for k, via := range seen {
			who := idName[k.id]
			if who == "" {
				who = fmt.Sprintf("id%d", k.id)
			}
			raised[who] = append(raised[who], k.typ+" via="+strings.Join(via, ","))
			alarmSummary = append(alarmSummary, fmt.Sprintf("member=%s id=%d type=%s via=%s",
				who, k.id, k.typ, strings.Join(via, ",")))
			if k.typ != "NOSPACE" {
				t.Errorf("%s: unexpected alarm %s", who, k.typ)
			}
		}

		if refused > 0 {
			probes = nil
			for _, m := range members {
				_, err := m.cli.Put(ctx, "fill/probe-after-alarm-"+m.name, value)
				probes = append(probes, fmt.Sprintf("%s refused=%v", m.name, err != nil))
				if err == nil {
					t.Errorf("%s accepted a write after the alarm was raised, so the gate is not cluster-wide", m.name)
				}
			}
			got, err := members[1].cli.Get(ctx, "fill/000001")
			readOK = err == nil && len(got.Kvs) == 1
			fmt.Printf("NOSPACE read_after_alarm member=m1 ok=%v err=%v\n", readOK, fmt.Sprint(err))
			if !readOK {
				t.Errorf("a read failed after the alarm: the cluster is not merely refusing writes")
			}
			cnt, cerr := members[0].cli.Get(ctx, "fill/", clientv3.WithPrefix(), clientv3.WithCountOnly())
			if cerr != nil {
				t.Errorf("counting keys: %v", cerr)
			}
			storedKeys = cnt.Count
			fmt.Printf("NOSPACE stored_keys=%d accepted=%d refused=%d (keys beyond accepted are entries applied before the alarm landed)\n",
				storedKeys, accepted, refused)
			// The HIGHEST key present, so "one write was applied and reported refused" can be told apart from
			// "none was": a gap between the last stored index and `accepted` is exactly those writes.
			if top, terr := members[0].cli.Get(ctx, "fill/", clientv3.WithPrefix(),
				clientv3.WithSort(clientv3.SortByKey, clientv3.SortDescend), clientv3.WithLimit(1)); terr == nil && len(top.Kvs) == 1 {
				fmt.Printf("NOSPACE last_key=%s accepted=%d refused=%d sent=%d\n", top.Kvs[0].Key, accepted, refused, sent)
			}
			if keys == 0 && storedKeys < int64(accepted) {
				t.Errorf("only %d keys stored for %d accepted writes", storedKeys, accepted)
			}
		}

		// Who leads NOW, not just after bring-up: the alarm's owner is the member that applied the crossing
		// entry, so naming the leader at boot would be a claim about a different instant.
		leaderEnd, termEnd := "<none>", uint64(0)
		for _, m := range members {
			if st := m.status(); st != nil && st.Leader != 0 {
				if n, ok := idName[st.Leader]; ok {
					leaderEnd, termEnd = n, st.RaftTerm
				}
			}
		}

		// Everything the run learned, printed while the bubble still holds the members.
		fmt.Printf("NOSPACE seed=%d keys=%d autocompact=%q arrival=%s mode=%s simtime_ms=%d scheduled=%d delivered=%d sent=%d accepted=%d refused=%d rate=%d value_bytes=%d quotas=%v spread_pct=%d\n",
			seed, keys, autoCompact, arrivalLine, arrivalMode(), horizonMs, scheduled, arrivalsSeen, sent, accepted, refused, rate, valueBytes, quotas, spreadPct)
		csvRow(seed, arrivalMode(), arrivalLine, rate, keys, autoCompact, valueBytes, quotas[0], horizonMs,
			scheduled, arrivalsSeen, accepted, refused, firstRefusalAtMs, refused > 0)
		if firstRefusal != "" {
			fmt.Printf("NOSPACE put_latency_sim_ms=%d (one accepted write, virtual)\n", firstPutSimMs)
			fmt.Printf("NOSPACE first_refusal_at_sim_ms=%d err=%q\n", firstRefusalAtMs, firstRefusal)
		}
		for i, m := range members {
			if st := m.status(); st != nil {
				fmt.Printf("NOSPACE db member=%s quota=%d size=%d in_use=%d headroom=%d\n",
					m.name, quotas[i], st.DbSize, st.DbSizeInUse, quotas[i]-st.DbSize)
			}
		}
		fmt.Printf("NOSPACE leader=%s alarm=%v\n", leader.name, alarmSummary)
		fmt.Printf("NOSPACE leader_end=%s term_end=%d\n", leaderEnd, termEnd)
		for _, m := range members {
			fmt.Printf("NOSPACE raised member=%s types=%v\n", m.name, raised[m.name])
		}
		fmt.Printf("NOSPACE probe_after_alarm %v read_ok=%v\n", probes, readOK)

		stopAll()

		if refused > 0 && len(seen) == 0 {
			t.Fatalf("%d writes were refused but no member raised an alarm, so the refusal was not the quota gate", refused)
		}
		if refused == 0 {
			fmt.Printf("NOSPACE fired=false writes=%d value_bytes=%d smallest_quota=%d\n", accepted, valueBytes, quotas[0])
			t.Logf("no NOSPACE: %d writes of %d B did not close the smallest quota (%d B)", accepted, valueBytes, quotas[0])
			if os.Getenv("DST_REQUIRE_FIRE") == "1" {
				t.Fatalf("nothing was refused in %d ms of simtime: %d writes of %d B cannot have reached a %d B quota",
					horizonMs, accepted, valueBytes, quotas[0])
			}
		}
		if refused > 0 && len(probes) != len(members) {
			t.Errorf("probed %d members after the alarm, want %d", len(probes), len(members))
		}
	})
	fmt.Printf("NOSPACE wall_ms=%d sim_ms=%d boot_sim_ms=%d fill_sim_ms=%d cpu_ms=%d (cpu is real, from getrusage)\n",
		time.Since(wallStart).Milliseconds(), horizonMs, bootMs, fillMs, cpuMs)
}

func arrivalMode() string {
	if os.Getenv("DST_ARRIVAL_MODE") == "channel" {
		return "channel"
	}
	return "schedule"
}

// csvRow appends one run's row to $DST_CSV, and csvTrace one arrival's row to $DST_TRACE_CSV. Both are opt-in:
// an unset variable writes nothing, so an ordinary run leaves no files behind.
func csvRow(seed int64, mode, arrival string, rate, keys int, autoCompact string, valueBytes int, quota int64,
	horizonMs int64, scheduled, delivered, accepted, refused int, firstRefusalMs int64, fired bool) {
	appendCSV("DST_CSV", fmt.Sprintf("%s,%d,%s,%d,%d,%s,%d,%d,%d,%d,%d,%d,%d,%d,%t\n",
		mode, seed, arrival, rate, keys, autoCompact, valueBytes, quota, horizonMs,
		scheduled, delivered, accepted, refused, firstRefusalMs, fired))
}

func csvTrace(atMs int64, accepted, refused int, dbSize int64) {
	appendCSV("DST_TRACE_CSV", fmt.Sprintf("%d,%d,%d,%d\n", atMs, accepted, refused, dbSize))
}

// sampledDB asks a member for its backend size every 25th arrival: one Status call per 25 writes is cheap and
// gives the trace the QUOTA DRAIN alongside the arrivals, so a figure can plot both on one time axis.
func sampledDB(m *clusterMember, sent int) int64 {
	if os.Getenv("DST_TRACE_CSV") == "" || sent%25 != 0 {
		return -1
	}
	if st := m.status(); st != nil {
		return st.DbSize
	}
	return -1
}

func appendCSV(env, line string) {
	path := os.Getenv(env)
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(line)
}
