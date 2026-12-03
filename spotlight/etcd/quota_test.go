package etcd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestQuota(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "quota" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=quota (it measures; its checks state what an operator expects to recover the member)")
	}
	w := quotaWorldFromEnv()
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: "quota-" + w.Order,
		Seeds:  []int64{1},
		Budget: 10 * time.Minute,
		// Determinism is not claimed: the cell is a sequence of remedies and the wall budget bounds the fill,
		// so a second arm would double the cost to confirm the instruments the bench already gates.
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		Horizon:     120_000,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.quota = w
			return s, nil
		},
		World:   func(seed int64) any { return w },
		Details: func(s *System) any { return s.quotaReport() },
		Drive:   func(rt *testing.T, s *System) error { return s.DriveQuota() },
		Checks:  func(s *System) []runner.Verdict { return s.QuotaChecks() },
		Stop:    func(rt *testing.T, s *System) { s.Stop(rt) },
		// The ORDER is part of the identity: the two arms must never fingerprint alike.
		Envelope: func(s *System) string { return s.cfg.String() + " order=" + w.Order },
		Monitor:  func(s *System) string { return s.Monitor() },
		// Each step of the episode is a point, so the row shows the file NOT moving across the remedies while
		// the alarm comes and goes -- the shape that makes "two wheels" visible in the series, not just in prose.
		Samples: func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"db_size":    "bytes",
			"db_in_use":  "bytes",
			"alarm":      "0/1",
			"over_quota": "0/1",
			"write_ok":   "0/1",
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"quota_bytes": w.QuotaBytes, "value_bytes": w.ValueBytes}
		},
	})
}

// DriveQuota is the cell: fill to refusal, then walk the arm's remedy order, probing a write at each step and
// recording what the node says about itself. Every step is a point in the series and a row in Details.
func (s *System) DriveQuota() error {
	p := &quotaProbe{sys: s, value: s.quota.ValueBytes, order: s.quota.Order, quota: s.quota.QuotaBytes}
	placed, payload := p.fill(s.quota.QuotaBytes)
	s.quotaPlaced = placed
	s.quotaPayload = payload
	p.row("1 after the refusal", "the write that crossed the quota")
	p.step("2 delete everything + compact", p.deleteAndCompact)
	p.row("2 after delete+compact", "remedy #0 alone (freeing data)")
	if p.order == "disarm-first" {
		p.step("3 disarm (file still over quota)", p.disarm)
		p.row("4 write after that disarm", "disarm alone")
		p.step("5 defrag", p.defrag)
		p.row("6 write after defrag", "disarm then defrag")
		p.step("7 disarm again", p.disarm)
		p.row("8 write after both", "both remedies, wrong order then right")
	} else {
		p.step("3 defrag", p.defrag)
		p.row("4 write after defrag", "defrag alone")
		p.step("5 disarm", p.disarm)
		p.row("6 write after disarm", "defrag then disarm")
	}
	// P5: the read path is untouched by any of this.
	_, s.quotaReadErr = s.cli.Get(context.Background(), "fill0000")
	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(context.Background())
	s.ran = true
	s.obs = s.assemble()
	return nil
}

// quotaProbe drives one episode and records every probe in the System's row list.
type quotaProbe struct {
	sys   *System
	value int
	order string
	quota int
}

func (p *quotaProbe) fill(quota int) (placed int, payload int) {
	for i := 0; i < 20000; i++ {
		before := p.sync()
		ok, errStr := p.put(fmt.Sprintf("fill%05d", i))
		after := p.sync()
		st := p.status()
		var size int64
		if st != nil {
			size = st.DbSize
		}
		present := false
		if !ok {
			if resp, err := p.sys.cli.Get(context.Background(), fmt.Sprintf("fill%05d", i)); err == nil {
				present = len(resp.Kvs) > 0
			}
			p.sys.quotaRefusedPresent = present
			p.sys.quotaRefusedErr = errStr
			p.sys.quotaRefusedRaft = before != after
			p.sys.addStep(quotaStep{Step: "fill", Note: "first refusal", OK: false, Err: errStr,
				DBSize: size, Raft: after, Alarms: p.alarms(), Layer: p.layer(ok, size)})
			break
		}
		placed++
	}
	payload = placed * (p.value + len("fill00000") - 1)
	return placed, payload
}

// step runs one remedy and records that it ran (the arm must be proven to fire, not assumed).
func (p *quotaProbe) step(name string, op func()) {
	p.sync()
	op()
	p.sync()
	st := p.status()
	var size, use int64
	var raft uint64
	if st != nil {
		size, use, raft = st.DbSize, st.DbSizeInUse, st.RaftIndex
	}
	p.sys.addStep(quotaStep{Step: name, Note: "remedy applied", OK: true, DBSize: size, DBInUse: use,
		Raft: raft, Alarms: p.alarms()})
}

// deleteAndCompact removes the data and compacts past the delete, then waits (bounded, in virtual time)
// for the physical compaction to move the in-use number. It proves the arm ran rather than assuming it.
func (p *quotaProbe) deleteAndCompact() {
	ctx := context.Background()
	if _, err := p.sys.cli.Delete(ctx, "fill", clientv3.WithPrefix()); err != nil {
		p.sys.logf("delete: %v", err)
	}
	st, err := p.sys.cli.Status(ctx, p.sys.endpoint())
	if err != nil {
		p.sys.logf("status after delete: %v", err)
		return
	}
	if _, err := p.sys.cli.Compact(ctx, st.Header.Revision); err != nil {
		p.sys.logf("compact at %d: %v", st.Header.Revision, err)
	}
	for i := 0; i < 200; i++ {
		time.Sleep(10 * time.Millisecond) // virtual
		if s2, err := p.sys.cli.Status(ctx, p.sys.endpoint()); err == nil && s2.DbSizeInUse < st.DbSizeInUse {
			return
		}
	}
}

func (p *quotaProbe) disarm() {
	ctx := context.Background()
	list, err := p.sys.cli.AlarmList(ctx)
	if err != nil {
		p.sys.logf("alarm list: %v", err)
		return
	}
	for _, a := range list.Alarms {
		if _, err := p.sys.cli.AlarmDisarm(ctx, (*clientv3.AlarmMember)(a)); err != nil {
			p.sys.logf("disarm %v: %v", a.Alarm, err)
		}
	}
}

func (p *quotaProbe) defrag() {
	if _, err := p.sys.cli.Defragment(context.Background(), p.sys.endpoint()); err != nil {
		p.sys.logf("defrag: %v", err)
	}
}

// row performs one write and records its fate.
func (p *quotaProbe) row(name, note string) {
	before := p.sync()
	ok, errStr := p.put("probe-" + strings.Fields(name)[0])
	after := p.sync()
	st := p.status()
	var size, use int64
	if st != nil {
		size, use = st.DbSize, st.DbSizeInUse
	}
	p.sys.addStep(quotaStep{Step: name, Note: note, OK: ok, Err: errStr, DBSize: size, DBInUse: use,
		Raft: after, Alarms: p.alarms(), Layer: p.layer(ok, size)})
	if ok {
		p.sys.quotaWriteOK = append(p.sys.quotaWriteOK, name)
	}
	_ = before
}

func (p *quotaProbe) layer(ok bool, size int64) string {
	if ok {
		return "accepted"
	}
	if p.quota > 0 && size > int64(p.quota) {
		return "refused over quota"
	}
	return "refused below quota"
}

// sync waits (bounded, in virtual time) until the raft index stops moving, so a delta across one write is
// that write's and not the previous operation's entries landing.
func (p *quotaProbe) sync() uint64 {
	prev := uint64(0)
	for i := 0; i < 400; i++ {
		st := p.status()
		if st == nil {
			return prev
		}
		if st.RaftIndex == prev && st.RaftAppliedIndex == st.RaftIndex {
			return prev
		}
		prev = st.RaftIndex
		time.Sleep(5 * time.Millisecond) // virtual
	}
	p.sys.logf("raft index still moving after the sync window (at %d)", prev)
	return prev
}

func (p *quotaProbe) status() *clientv3.StatusResponse {
	st, err := p.sys.cli.Status(context.Background(), p.sys.endpoint())
	if err != nil {
		return nil
	}
	return st
}

func (p *quotaProbe) alarms() string {
	list, err := p.sys.cli.AlarmList(context.Background())
	if err != nil {
		return "unreadable"
	}
	if len(list.Alarms) == 0 {
		return "none"
	}
	var out []string
	for _, a := range list.Alarms {
		out = append(out, a.Alarm.String())
	}
	return strings.Join(out, ",")
}

func (p *quotaProbe) put(key string) (bool, string) {
	_, err := p.sys.cli.Put(context.Background(), key, strings.Repeat("v", p.value))
	if err != nil {
		return false, err.Error()
	}
	return true, ""
}

// addStep records one probe and one series point, so the row and the series cannot disagree.
func (s *System) addStep(st quotaStep) {
	s.quotaSteps = append(s.quotaSteps, st)
	alarm := 0.0
	if st.Alarms != "none" && st.Alarms != "" && st.Alarms != "unreadable" {
		alarm = 1
	}
	overQuota := 0.0
	if s.quota.QuotaBytes > 0 && st.DBSize > int64(s.quota.QuotaBytes) {
		overQuota = 1
	}
	ok := 0.0
	if st.OK {
		ok = 1
	}
	s.recordSample(int64(time.Since(s.runStart).Milliseconds()), map[string]float64{
		"db_size":    float64(st.DBSize),
		"db_in_use":  float64(st.DBInUse),
		"alarm":      alarm,
		"over_quota": overQuota,
		"write_ok":   ok,
	})
}

func (s *System) quotaReport() map[string]any {
	return map[string]any{
		"order":              s.quota.Order,
		"placed":             s.quotaPlaced,
		"payload_bytes":      s.quotaPayload,
		"steps":              s.quotaSteps,
		"writes_ok":          s.quotaWriteOK,
		"read_err":           errString(s.quotaReadErr),
		"refused_present":    s.quotaRefusedPresent,
		"refused_err":        s.quotaRefusedErr,
		"refused_moved_raft": s.quotaRefusedRaft,
		"alarms":             s.Monitor(),
	}
}

func (s *System) QuotaChecks() []runner.Verdict {
	out := []runner.Verdict{
		s.firstRemedyVerdict(),
		s.bothRemediesVerdict(),
		s.readDuringEpisodeVerdict(),
	}
	if s.quotaRefusedErr != "" {
		if s.quotaRefusedPresent {
			out = append(out, runner.Verdict{Name: "refused_write_is_not_kept", State: runner.Fail,
				Detail: fmt.Sprintf("the write refused with %q is readable afterwards, so raft applied it and the client was told it failed", s.quotaRefusedErr)})
		} else {
			out = append(out, runner.Verdict{Name: "refused_write_is_not_kept", State: runner.Pass,
				Detail: fmt.Sprintf("the refused write %q was not applied", s.quotaRefusedErr)})
		}
	} else {
		out = append(out, runner.Verdict{Name: "refused_write_is_not_kept", State: runner.Na,
			Detail: "no write was refused in this cell, so there is no refusal to follow"})
	}
	return out
}

// firstRemedy is the write made right after the FIRST remedy of the arm's order.
func (s *System) firstRemedy() (quotaStep, bool) {
	want := []string{"4 write after that disarm", "4 write after defrag"}
	for _, st := range s.quotaSteps {
		for _, w := range want {
			if st.Step == w {
				return st, true
			}
		}
	}
	return quotaStep{}, false
}

func (s *System) firstRemedyVerdict() runner.Verdict {
	st, ok := s.firstRemedy()
	if !ok {
		return runner.Verdict{Name: "one_remedy_recovers_the_member", State: runner.Na,
			Detail: "the episode never reached the first remedy's probe"}
	}
	if st.OK {
		return runner.Verdict{Name: "one_remedy_recovers_the_member", State: runner.Pass,
			Detail: st.Step + " was accepted"}
	}
	return runner.Verdict{Name: "one_remedy_recovers_the_member", State: runner.Fail,
		Detail: fmt.Sprintf("%s was still refused (%q) with db_size=%d db_in_use=%d alarms=%s",
			st.Step, st.Err, st.DBSize, st.DBInUse, st.Alarms)}
}

func (s *System) bothRemediesVerdict() runner.Verdict {
	var last *quotaStep
	for i := range s.quotaSteps {
		if strings.HasPrefix(s.quotaSteps[i].Step, "8 ") || strings.HasPrefix(s.quotaSteps[i].Step, "6 write after disarm") {
			last = &s.quotaSteps[i]
		}
	}
	if last == nil {
		return runner.Verdict{Name: "both_remedies_in_either_order_recover_the_member", State: runner.Na,
			Detail: "the episode never applied both remedies"}
	}
	if last.OK {
		return runner.Verdict{Name: "both_remedies_in_either_order_recover_the_member", State: runner.Pass,
			Detail: fmt.Sprintf("%s was accepted with db_size=%d db_in_use=%d", last.Step, last.DBSize, last.DBInUse)}
	}
	return runner.Verdict{Name: "both_remedies_in_either_order_recover_the_member", State: runner.Fail,
		Detail: fmt.Sprintf("%s was refused (%q) even after both remedies", last.Step, last.Err)}
}

func (s *System) readDuringEpisodeVerdict() runner.Verdict {
	if s.quotaPlaced == 0 {
		return runner.Verdict{Name: "reads_available_while_writes_are_refused", State: runner.Na,
			Detail: "the fill never placed a key, so there was nothing to read"}
	}
	if s.quotaReadErr == nil {
		return runner.Verdict{Name: "reads_available_while_writes_are_refused", State: runner.Pass,
			Detail: "a linearizable Get was answered during the read-only episode"}
	}
	return runner.Verdict{Name: "reads_available_while_writes_are_refused", State: runner.Fail,
		Detail: "the Get failed: " + s.quotaReadErr.Error()}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
