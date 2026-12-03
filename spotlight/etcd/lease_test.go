package etcd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/core"
	export "github.com/lawRathod/GoDES/export/seam"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestLease(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "lease" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=lease (it measures; its checks state what a lease holder believes)")
	}
	w := leaseWorldFromEnv()
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: "lease",
		Seeds:  []int64{1},
		Budget: 10 * time.Minute,
		// Determinism is not claimed: the load writers race the renewals for the same device, and that race is
		// the measurement -- a second arm would bind the answer to one interleaving.
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		Horizon:     core.SimTime(w.RunMs + w.TTLSeconds*1000 + 5000),
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.lease = w
			return s, nil
		},
		World:    func(seed int64) any { return w },
		Details:  func(s *System) any { return s.leaseReport() },
		Drive:    func(rt *testing.T, s *System) error { return s.DriveLease() },
		Checks:   func(s *System) []runner.Verdict { return s.LeaseChecks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() + " " + w.String() },
		Monitor:  func(s *System) string { return s.Monitor() },
		// The lease's own view over time: renewal is a RATE against a deadline, so a scalar at the end cannot
		// show that the TTL was being met and then was not.
		Samples: func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"ttl_s":        "s",
			"keys_present": "count",
			"renewals":     "count",
		},
		// The deadline the whole cell is about: the TTL the renewals must beat.
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"ttl": int(w.TTLSeconds * 1000), "run": w.RunMs}
		},
	})
}

func (s *System) DriveLease() error {
	w := s.lease
	ctx := context.Background()
	val := strings.Repeat("v", s.cfg.ValueBytes)
	keys := make([]string, 0, w.LeasedKeys)

	grant, err := s.cli.Grant(ctx, int64(w.TTLSeconds))
	if err != nil {
		s.leaseStage, s.leaseStageErr = "grant", err.Error()
		s.leaseFinalTTL = -1
		return nil
	}
	leaseID := grant.ID
	for i := 0; i < w.LeasedKeys; i++ {
		k := fmt.Sprintf("lease%03d", i)
		if _, err := s.cli.Put(ctx, k, val, clientv3.WithLease(leaseID)); err != nil {
			survived := 0
			for _, kk := range keys {
				if resp, gerr := s.cli.Get(ctx, kk); gerr == nil && len(resp.Kvs) > 0 {
					survived++
				}
			}
			s.leaseStage, s.leaseStageErr = "attach", err.Error()
			s.leaseAttachedBefore, s.leaseSurvived = len(keys), survived
			s.leaseFinalTTL, s.leasePresent = -1, survived
			s.leaseKeys = keys
			// One point of the series even on this path: the row exists to say WHEN the attach failed, and a
			// row with no series is a claim nobody can read a time off.
			s.recordSample(int64(time.Since(s.runStart).Milliseconds()), map[string]float64{
				"ttl_s":        -1,
				"keys_present": float64(survived),
				"renewals":     0,
			})
			s.alarms = nil
			s.alarmRead = false
			s.readAlarms(ctx)
			s.ran = true
			s.obs = s.assemble()
			return nil
		}
		keys = append(keys, k)
	}
	s.leaseKeys = keys

	// The client that never dies: it renews for the whole run and we count what comes back.
	kaCtx, kaCancel := context.WithCancel(ctx)
	defer kaCancel()
	kaCh, err := s.cli.KeepAlive(kaCtx, leaseID)
	if err != nil {
		s.leaseStage, s.leaseStageErr = "keepalive", err.Error()
		return nil
	}
	renewals, kaErrs := 0, 0
	var lastTTL int64
	var mu sync.Mutex
	go func() {
		for resp := range kaCh {
			mu.Lock()
			if resp == nil || resp.TTL <= 0 {
				kaErrs++
			} else {
				renewals++
				lastTTL = resp.TTL
			}
			mu.Unlock()
		}
	}()

	// Competing load: independent writers, so renewals queue behind real commits rather than idle.
	loadDone := make(chan struct{}, w.Load)
	for i := 0; i < w.Load; i++ {
		go func(i int) {
			defer func() { loadDone <- struct{}{} }()
			for j := 0; j < 100000; j++ {
				if _, err := s.cli.Put(ctx, fmt.Sprintf("load%02d-%06d", i, j), val); err != nil {
					return
				}
				time.Sleep(5 * time.Millisecond) // virtual
			}
		}(i)
	}

	var samples []leaseSample
	for elapsed := 0; elapsed < w.RunMs; elapsed += 250 {
		time.Sleep(250 * time.Millisecond) // virtual
		smp := leaseSample{AtMs: int64(elapsed + 250)}
		if ttlResp, err := s.cli.TimeToLive(ctx, leaseID, clientv3.WithAttachedKeys()); err == nil {
			smp.TTL = ttlResp.TTL
			smp.Present = len(ttlResp.Keys)
		} else {
			smp.TTL = -1 // "requested lease not found" and friends
		}
		if smp.TTL < 0 {
			// Count the keys directly once the lease is gone: the node's answer about the lease is no
			// longer evidence about the keys.
			present := 0
			for _, k := range keys {
				if resp, err := s.cli.Get(ctx, k); err == nil && len(resp.Kvs) > 0 {
					present++
				}
			}
			smp.Present = present
		}
		samples = append(samples, smp)
		mu.Lock()
		n := renewals
		mu.Unlock()
		s.recordSample(smp.AtMs, map[string]float64{
			"ttl_s":        float64(smp.TTL),
			"keys_present": float64(smp.Present),
			"renewals":     float64(n),
		})
	}
	close(loadDone)
	for i := 0; i < w.Load; i++ {
		<-loadDone
	}

	// The end state, read two ways: the lease, and the keys by name.
	finalTTL := int64(-2)
	if ttlResp, err := s.cli.TimeToLive(ctx, leaseID, clientv3.WithAttachedKeys()); err == nil {
		finalTTL = ttlResp.TTL
	} else {
		finalTTL = -1
	}
	present := 0
	for _, k := range keys {
		if resp, err := s.cli.Get(ctx, k); err == nil && len(resp.Kvs) > 0 {
			present++
		}
	}
	s.leaseFinalTTL, s.leasePresent = finalTTL, present
	s.leaseSamples = samples
	mu.Lock()
	s.leaseRenewals, s.leaseKAErrs, s.leaseLastTTL = renewals, kaErrs, lastTTL
	mu.Unlock()
	s.leaseFsyncs = export.SeamIORead()
	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(ctx)
	s.ran = true
	s.obs = s.assemble()
	return nil
}

func (s *System) leaseReport() map[string]any {
	return map[string]any{
		"ttl_s":            s.lease.TTLSeconds,
		"leased_keys":      s.lease.LeasedKeys,
		"load":             s.lease.Load,
		"run_ms":           s.lease.RunMs,
		"stage":            s.leaseStage,
		"stage_err":        s.leaseStageErr,
		"attached_before":  s.leaseAttachedBefore,
		"survived":         s.leaseSurvived,
		"renewals":         s.leaseRenewals,
		"keepalive_errors": s.leaseKAErrs,
		"last_ttl":         s.leaseLastTTL,
		"final_ttl":        s.leaseFinalTTL,
		"keys_present":     s.leasePresent,
		"virtual_ms":       s.leaseVirtualMs(),
		"fsyncs":           s.leaseFsyncs,
		"samples":          s.leaseSamples,
		"alarms":           s.Monitor(),
	}
}

func (s *System) leaseVirtualMs() int64 { return int64(time.Since(s.runStart).Milliseconds()) }

// LeaseChecks state what a lease HOLDER believes: that a live renewing client keeps its lease, and that keys
// attached to it stay. A FAIL here is data loss visible to an application, not a latency cost.
func (s *System) LeaseChecks() []runner.Verdict {
	out := []runner.Verdict{}
	if s.leaseStage != "" {
		out = append(out, runner.Verdict{Name: "keys_survived_their_lease", State: runner.Fail,
			Detail: fmt.Sprintf("%s failed (%q); %d key(s) attached before the failure, %d still present",
				s.leaseStage, s.leaseStageErr, s.leaseAttachedBefore, s.leaseSurvived)})
		out = append(out, runner.Verdict{Name: "attach_completed_before_the_ttl", State: runner.Fail,
			Detail: fmt.Sprintf("the %d-key attach did not finish inside the %d s TTL", s.lease.LeasedKeys, s.lease.TTLSeconds)})
		return out
	}
	if s.leasePresent == s.lease.LeasedKeys && s.leaseFinalTTL > 0 {
		out = append(out, runner.Verdict{Name: "keys_survived_their_lease", State: runner.Pass,
			Detail: fmt.Sprintf("%d/%d key(s) present, lease TTL %d s after %d renewal(s)",
				s.leasePresent, s.lease.LeasedKeys, s.leaseFinalTTL, s.leaseRenewals)})
	} else {
		out = append(out, runner.Verdict{Name: "keys_survived_their_lease", State: runner.Fail,
			Detail: fmt.Sprintf("%d/%d key(s) present, final TTL %d, %d renewal(s), %d keepalive error(s) -- a live client lost its lease",
				s.leasePresent, s.lease.LeasedKeys, s.leaseFinalTTL, s.leaseRenewals, s.leaseKAErrs)})
	}
	out = append(out, runner.Verdict{Name: "attach_completed_before_the_ttl", State: runner.Pass,
		Detail: fmt.Sprintf("all %d key(s) attached inside the %d s TTL", s.lease.LeasedKeys, s.lease.TTLSeconds)})
	return out
}
