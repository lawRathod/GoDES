package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"
)

type svc struct {
	mu      sync.Mutex
	l0ms    float64
	conc    int
	growth  float64
	killAt  time.Time
	armed   bool
	armTill time.Time
	factor  float64

	inflight int
	peak     int
	started  int
	done     int
	canceled int

	lat []float64

	holdStop chan struct{}
	holdN    int
}

func envF(k string, def float64) float64 {
	if v := os.Getenv(k); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

func envI(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// latency is the service time at this instant for n requests in flight. Identical arithmetic to the bench.
func (s *svc) latency(n int) float64 {
	s.mu.Lock()
	killed := !s.killAt.IsZero() && time.Now().After(s.killAt)
	s.mu.Unlock()
	if killed {
		return 0 // the kill switch: the service answers at once, so an attempt returns inside its deadline
	}
	l := s.l0ms
	if n > s.conc && s.conc > 0 {
		l *= math.Pow(float64(n)/float64(s.conc), s.growth)
	}
	s.mu.Lock()
	armed, factor := s.armed && time.Now().Before(s.armTill), s.factor
	s.mu.Unlock()
	if armed {
		l *= factor
	}
	return l
}

func (s *svc) work(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.inflight++
	if s.inflight > s.peak {
		s.peak = s.inflight
	}
	n := s.inflight
	s.started++
	s.mu.Unlock()

	wait := time.Duration(s.latency(n) * float64(time.Millisecond))
	t := time.NewTimer(wait)
	start := time.Now()
	cancelled := false
	select {
	case <-t.C:
	case <-r.Context().Done():
		t.Stop()
		cancelled = true
	}
	took := time.Since(start).Milliseconds()

	s.mu.Lock()
	s.inflight--
	if cancelled {
		s.canceled++
	} else {
		s.done++
	}
	s.lat = append(s.lat, float64(took))
	if len(s.lat) > 4096 {
		s.lat = s.lat[len(s.lat)-4096:]
	}
	s.mu.Unlock()

	if cancelled {
		// 499 is nginx's "client closed request": the work was abandoned, not failed.
		w.WriteHeader(499)
		return
	}
	fmt.Fprintf(w, "{\"n\":%d,\"took_ms\":%d}\n", n, took)
}

func (s *svc) trigger(w http.ResponseWriter, r *http.Request) {
	on := r.URL.Query().Get("on") == "1"
	ms := envI("TRIGGER_MS", 15000)
	if v := r.URL.Query().Get("ms"); v != "" {
		ms, _ = strconv.Atoi(v)
	}
	s.mu.Lock()
	s.armed = on
	s.armTill = time.Now().Add(time.Duration(ms) * time.Millisecond)
	s.mu.Unlock()
	fmt.Fprintf(w, "{\"armed\":%v,\"for_ms\":%d}\n", on, ms)
}

// kill arms the kill switch after d ms: from then the service returns immediately (brief 04's m-kill arm).
func (s *svc) kill(w http.ResponseWriter, r *http.Request) {
	ms, _ := strconv.Atoi(r.URL.Query().Get("after_ms"))
	s.mu.Lock()
	if ms > 0 {
		s.killAt = time.Now().Add(time.Duration(ms) * time.Millisecond)
	} else {
		s.killAt = time.Time{}
	}
	at := s.killAt
	s.mu.Unlock()
	fmt.Fprintf(w, "{\"kill_at\":%q}\n", at.Format(time.RFC3339Nano))
}

func (s *svc) stats(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	inf, peak, st, dn, cn := s.inflight, s.peak, s.started, s.done, s.canceled
	l := append([]float64(nil), s.lat...)
	s.mu.Unlock()
	sort.Float64s(l)
	p := func(q float64) float64 {
		if len(l) == 0 {
			return 0
		}
		return l[int(q*float64(len(l)-1))]
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"inflight": inf, "peak": peak, "started": st, "completed": dn, "cancelled": cn,
		"p50_ms": p(0.5), "p99_ms": p(0.99), "n_samples": len(l),
		"latency_at_16": s.latency(16), "latency_at_14": s.latency(14),
		"l0_ms": s.l0ms, "c": s.conc, "growth": s.growth,
	})
}

// probe reports the latency the deployed service would serve at a chosen in-flight count.
func (s *svc) probe(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n < 1 {
		n = 16
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"n": n, "latency_ms": s.latency(n), "inflight": s.inflight})
}

// hold keeps n background requests in flight so a benchmark request observes L(n+1) without needing the worker to
// saturate. One holder per request, each re-entering immediately, so the count is n (+ the request under test).
func (s *svc) hold(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	holdMs := envF("HOLD_MS", 0)
	if v := r.URL.Query().Get("ms"); v != "" {
		holdMs, _ = strconv.ParseFloat(v, 64)
	}
	if holdMs <= 0 {
		holdMs = s.latency(n + 1)
	}

	s.mu.Lock()
	if s.holdStop != nil {
		close(s.holdStop)
		s.holdStop = nil
	}
	if n > 0 {
		stop := make(chan struct{})
		s.holdStop = stop
		s.holdN = n
		for i := 0; i < n; i++ {
			go func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					s.mu.Lock()
					s.inflight++
					if s.inflight > s.peak {
						s.peak = s.inflight
					}
					s.started++
					s.mu.Unlock()
					time.Sleep(time.Duration(holdMs * float64(time.Millisecond)))
					s.mu.Lock()
					s.inflight--
					s.done++
					s.mu.Unlock()
				}
			}()
		}
	}
	held := s.holdN
	s.mu.Unlock()
	fmt.Fprintf(w, "{\"holding\":%d,\"ms\":%.0f}\n", held, holdMs)
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.SetPrefix("downstream: ")
	s := &svc{
		l0ms:   envF("L0_MS", 8000),
		conc:   envI("C_LIMIT", 14),
		growth: envF("GROWTH", 3),
		factor: envF("TRIGGER_FACTOR", 3),
	}
	addr := fmt.Sprintf(":%d", envI("PORT", 8080))
	mux := http.NewServeMux()
	mux.HandleFunc("/work", s.work)
	mux.HandleFunc("/trigger", s.trigger)
	mux.HandleFunc("/stats", s.stats)
	mux.HandleFunc("/probe", s.probe)
	mux.HandleFunc("/hold", s.hold)
	mux.HandleFunc("/kill", s.kill)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	log.Printf("listening %s l0=%.0fms c=%d growth=%.1f factor=%.1f", addr, s.l0ms, s.conc, s.growth, s.factor)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("serve: %v", err)
	}
}
