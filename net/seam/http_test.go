package seam

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/net/fake"
)

const (
	httpLatencyMs   = 10 // per one-way message
	httpWindowStart = 5  // partition window, virtual ms: opens right after the
	httpWindowEnd   = 45 // first request, so later requests meet the split
	httpClients     = 3
	httpPerClient   = 4
	httpReqTimeout  = 60 * time.Millisecond
	httpPace        = 10 * time.Millisecond
	httpJitterMs    = 8 // seeded per-message jitter, so the seed controls the timeline
)

type httpResult struct {
	ok bool
	ms int64 // virtual ms at completion
}

func TestHTTPInBubble(t *testing.T) {
	var (
		results  [][]httpResult
		ok, fail atomic.Int64
		routed   bool
		virtual  time.Duration
	)
	wallStart := time.Now()

	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(42, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		bubbleStart := time.Now() // virtual
		now := func() core.SimTime {
			return core.SimTime(time.Since(bubbleStart).Milliseconds())
		}
		pol := &jitterPolicy{
			partition: fake.NewPartitionPolicy(now, fake.PartitionConfig{
				StartMs: httpWindowStart,
				EndMs:   httpWindowEnd,
				GroupFn: func(host string) int {
					if strings.HasPrefix(host, "client-") {
						return 0
					}
					return 1
				},
			}),
			sim:    sim,
			base:   httpLatencyMs,
			jitter: httpJitterMs,
		}
		reg := NewWithPolicy(sim, pol)
		reg.SetDelivery(func(delay core.SimTime, deliver func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, deliver)
		})
		reg.DeclareHost("127.0.0.1")
		if !reg.Install() {
			return // stock build: asserted after the bubble
		}
		routed = true
		defer reg.Uninstall()

		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "ok")
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
		synctest.Wait()

		url := "http://" + ln.Addr().String() + "/"
		client := &http.Client{Timeout: httpReqTimeout}
		results = make([][]httpResult, httpClients)

		var wg sync.WaitGroup
		for c := 0; c < httpClients; c++ {
			wg.Add(1)
			go func(c int) {
				defer wg.Done()
				for i := 0; i < httpPerClient; i++ {
					res := getOnce(client, url, bubbleStart)
					results[c] = append(results[c], res)
					if res.ok {
						ok.Add(1)
					} else {
						fail.Add(1)
					}
					time.Sleep(httpPace)
				}
			}(c)
		}
		wg.Wait()
		virtual = time.Since(bubbleStart)

		defer func() {
			_ = srv.Close()
			_ = ln.Close()
			time.Sleep(5 * time.Millisecond)
		}()

		last := func(want bool) int64 {
			var at int64 = -1
			for _, per := range results {
				for _, r := range per {
					if r.ok == want && r.ms > at {
						at = r.ms
					}
				}
			}
			return at
		}
		if fail.Load() == 0 {
			t.Fatalf("no request failed during the partition window: %d ok, %d fail", ok.Load(), fail.Load())
		}
		if ok.Load() == 0 {
			t.Fatalf("every request failed: %d fail", fail.Load())
		}
		if last(true) <= last(false) {
			t.Fatalf("no request succeeded after the last failure (last ok=%d, last fail=%d): "+
				"the partition did not heal", last(true), last(false))
		}
	})

	wallMs := time.Since(wallStart).Milliseconds()
	if wallMs == 0 {
		wallMs = 1
	}
	if !routed {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
	fmt.Printf("NETSEAMHTTP ok=%d fail=%d virtual_ms=%d wall_ms=%d digest=%016x\n",
		ok.Load(), fail.Load(), virtual.Milliseconds(), wallMs, digest(results))
}

// getOnce issues one request and records whether it succeeded and when it
// finished on the virtual clock.
func getOnce(client *http.Client, url string, bubbleStart time.Time) httpResult {
	ctx, cancel := context.WithTimeout(context.Background(), httpReqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return httpResult{ms: time.Since(bubbleStart).Milliseconds()}
	}
	resp, err := client.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	return httpResult{
		ok: err == nil && resp != nil && resp.StatusCode == http.StatusOK,
		ms: time.Since(bubbleStart).Milliseconds(),
	}
}

// digest fingerprints the per-client outcome vectors in canonical order.
func digest(results [][]httpResult) uint64 {
	h := fnv.New64a()
	for c, per := range results {
		for i, r := range per {
			_, _ = fmt.Fprintf(h, "%d:%d:%t:%d;", c, i, r.ok, r.ms)
		}
	}
	return h.Sum64()
}

type jitterPolicy struct {
	partition *fake.PartitionPolicy
	sim       *core.Simulation
	base      core.SimTime
	jitter    core.SimTime
}

func (p *jitterPolicy) Latency(src, dst string, payload []byte) core.SimTime {
	if p.jitter <= 0 {
		return p.base
	}
	return p.base + core.SimTime(p.sim.Substream("netseam.http.jitter").Int64N(int64(p.jitter)+1))
}

func (p *jitterPolicy) ShouldDrop(src, dst string, payload []byte) bool {
	return p.partition.ShouldDrop(src, dst, payload)
}
