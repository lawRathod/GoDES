package etcd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestMetrics(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "metrics" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=metrics (it measures the metric the gate actually reads)")
	}
	w := metricsWorldFromEnv()
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: "metrics-inversion",
		Seeds:  []int64{1},
		Budget: 10 * time.Minute,
		// Determinism is not claimed: this cell's evidence is a scrape taken at the instant of a refusal, and a
		// second arm would double the cost to confirm instruments the quiet bench gates.
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		Horizon:     core.SimTime(w.Keys*w.Over*2 + 5000),
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			s, err := Build(rt, e, w.config())
			if err != nil {
				return nil, err
			}
			s.metrics = w
			return s, nil
		},
		World:    func(seed int64) any { return w },
		Details:  func(s *System) any { return s.metricsReport() },
		Drive:    func(rt *testing.T, s *System) error { return s.DriveMetrics() },
		Checks:   func(s *System) []runner.Verdict { return s.MetricsChecks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() + " " + w.String() },
		Monitor:  func(s *System) string { return s.Monitor() },
		// Both gauges over time, because the claim is about which one MOVES with the gate.
		Samples: func(s *System) []runner.Sample { return s.expSamples },
		Units: map[string]string{
			"alloc_bytes":  "bytes",
			"in_use_bytes": "bytes",
			"alloc_pct":    "%",
			"in_use_pct":   "%",
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"quota_bytes": w.QuotaBytes, "writes": w.Keys * w.Over}
		},
	})
}

func (s *System) DriveMetrics() error {
	w := s.metrics
	ctx := context.Background()
	s.metricsFirstRefusal = -1
	s.scrapeMetrics(w, "fresh")
	val := strings.Repeat("v", w.ValueBytes)
	writes, errs := 0, 0
	for round := 0; round < w.Over; round++ {
		for i := 0; i < w.Keys; i++ {
			_, perr := s.cli.Put(ctx, fmt.Sprintf("k%04d", i), val)
			writes++
			if perr != nil {
				errs++
				if s.metricsFirstRefusal < 0 {
					s.metricsFirstRefusal = int64(writes)
					st := s.scrapeMetrics(w, "first-refusal")
					s.metricsAllocAtRefusal, s.metricsInUseAtRefusal = st.Alloc, st.InUse
				}
			}
		}
	}
	s.metricsWrites, s.metricsErrors = writes, errs
	s.scrapeMetrics(w, "end")
	st, _ := s.cli.Status(ctx, s.endpoint())
	if st != nil {
		if _, err := s.cli.Compact(ctx, st.Header.Revision); err != nil {
			s.logf("compact: %v", err)
		}
		time.Sleep(200 * time.Millisecond) // virtual
	}
	if list, err := s.cli.AlarmList(ctx); err == nil {
		for _, a := range list.Alarms {
			if _, derr := s.cli.AlarmDisarm(ctx, (*clientv3.AlarmMember)(a)); derr != nil {
				s.logf("disarm: %v", derr)
			}
		}
	}
	post := s.scrapeMetrics(w, "post-compact")
	_, s.metricsPostErr = s.cli.Put(ctx, "post-compact", val)
	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(ctx)
	s.ran = true
	s.obs = s.assemble()
	_ = post
	return nil
}

// scrapeMetrics reads both gauges from the node's own /metrics, over the seam, and records the point.
func (s *System) scrapeMetrics(w metricsWorld, label string) metricSample {
	smp := metricSample{Label: label}
	resp, err := http.Get("http://" + w.Metrics + "/metrics")
	if err != nil {
		s.metricsScrapeErr = err.Error()
		return smp
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	vals := map[string]int64{}
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		for _, name := range []string{"etcd_mvcc_db_total_size_in_bytes", "etcd_mvcc_db_total_size_in_use_in_bytes"} {
			if strings.HasPrefix(line, name+" ") {
				f, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, name+" ")), 64)
				vals[name] = int64(f)
			}
		}
	}
	smp.Alloc, smp.InUse = vals["etcd_mvcc_db_total_size_in_bytes"], vals["etcd_mvcc_db_total_size_in_use_in_bytes"]
	if st, err := s.cli.Status(context.Background(), s.endpoint()); err == nil {
		smp.StatusSize, smp.StatusInUse = st.DbSize, st.DbSizeInUse
	}
	if w.QuotaBytes > 0 {
		smp.AllocPct = fmt.Sprintf("%.1f", 100*float64(smp.Alloc)/float64(w.QuotaBytes))
		smp.InUsePct = fmt.Sprintf("%.1f", 100*float64(smp.InUse)/float64(w.QuotaBytes))
	}
	s.metricsSamples = append(s.metricsSamples, smp)
	s.recordSample(int64(time.Since(s.runStart).Milliseconds()), map[string]float64{
		"alloc_bytes":  float64(smp.Alloc),
		"in_use_bytes": float64(smp.InUse),
		"alloc_pct":    100 * float64(smp.Alloc) / float64(w.QuotaBytes),
		"in_use_pct":   100 * float64(smp.InUse) / float64(w.QuotaBytes),
	})
	return smp
}

// metricsScrape returns the named scrape, or false when it never happened.
func (s *System) metricsScrape(label string) (metricSample, bool) {
	for _, smp := range s.metricsSamples {
		if smp.Label == label {
			return smp, true
		}
	}
	return metricSample{}, false
}

func (s *System) metricsReport() map[string]any {
	return map[string]any{
		"keys":              s.metrics.Keys,
		"value_bytes":       s.metrics.ValueBytes,
		"over":              s.metrics.Over,
		"writes":            s.metricsWrites,
		"errors":            s.metricsErrors,
		"live_data":         s.metrics.logicalBytes(),
		"first_refusal_at":  s.metricsFirstRefusal,
		"alloc_at_refusal":  s.metricsAllocAtRefusal,
		"in_use_at_refusal": s.metricsInUseAtRefusal,
		"scrapes":           s.metricsSamples,
		"scrape_err":        s.metricsScrapeErr,
		"post_compact_err":  errString(s.metricsPostErr),
		"alarms":            s.Monitor(),
	}
}

func (s *System) MetricsChecks() []runner.Verdict {
	out := []runner.Verdict{}
	post, ok := s.metricsScrape("post-compact")
	switch {
	case !ok || s.metricsPostErr == nil:
		out = append(out, runner.Verdict{Name: "quota_follows_the_guidance_metric", State: runner.Na,
			Detail: "no refused write after the compaction, so the two gauges were never separated"})
	case post.InUse < int64(s.metrics.QuotaBytes):
		out = append(out, runner.Verdict{Name: "quota_follows_the_guidance_metric", State: runner.Fail,
			Detail: fmt.Sprintf("after compacting, the write was refused with in_use at %d B (%.1f%% of quota) while alloc was %d B (%.1f%%): the gate reads alloc, not in_use",
				post.InUse, 100*float64(post.InUse)/float64(s.metrics.QuotaBytes),
				post.Alloc, 100*float64(post.Alloc)/float64(s.metrics.QuotaBytes))})
	default:
		out = append(out, runner.Verdict{Name: "quota_follows_the_guidance_metric", State: runner.Pass,
			Detail: fmt.Sprintf("the post-compaction refusal had in_use at %.1f%% of quota, so the guidance's metric did decide it",
				100*float64(post.InUse)/float64(s.metrics.QuotaBytes))})
	}
	// The scrapes must agree with the node's own status, or the gauge is not the gate's input at all.
	agree := 0
	for _, smp := range s.metricsSamples {
		if smp.Alloc == smp.StatusSize && smp.InUse == smp.StatusInUse {
			agree++
		}
	}
	if len(s.metricsSamples) == 0 {
		out = append(out, runner.Verdict{Name: "scraped_gauges_match_the_node_status", State: runner.Na,
			Detail: "nothing was scraped"})
	} else if agree == len(s.metricsSamples) {
		out = append(out, runner.Verdict{Name: "scraped_gauges_match_the_node_status", State: runner.Pass,
			Detail: fmt.Sprintf("%d/%d scrape(s) matched status", agree, len(s.metricsSamples))})
	} else {
		out = append(out, runner.Verdict{Name: "scraped_gauges_match_the_node_status", State: runner.Fail,
			Detail: fmt.Sprintf("only %d/%d scrape(s) matched the node's status", agree, len(s.metricsSamples))})
	}
	return out
}
