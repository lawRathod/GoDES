package fake

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Compile-time interface checks.
var _ NetworkPolicy = (*SimpleNetworkPolicy)(nil)

func TestSimpleNetworkPolicyNoFaults(t *testing.T) {
	policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
		Latency:  time.Duration(5) * time.Millisecond,
		DropRate: 0.0,
	})

	if policy.ShouldDrop("a", "b", []byte("msg")) {
		t.Fatal("expected no drop with 0.0 rate")
	}
	if got := policy.Latency("a", "b", []byte("msg")); got != time.Duration(5)*time.Millisecond {
		t.Fatalf("expected latency 5, got %d", got)
	}
}

func TestSimpleNetworkPolicyAlwaysDrop(t *testing.T) {
	policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
		Latency:  time.Duration(1) * time.Millisecond,
		DropRate: 1.0,
	})

	if !policy.ShouldDrop("a", "b", []byte("x")) {
		t.Fatal("expected drop with 1.0 rate")
	}
}

func TestSimpleNetworkPolicyClampsNegativeDropRate(t *testing.T) {
	policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
		Latency:  time.Duration(1) * time.Millisecond,
		DropRate: -0.5,
	})
	for i := 0; i < 10; i++ {
		if policy.ShouldDrop("a", "b", []byte{byte(i)}) {
			t.Fatal("expected no drop with negative clamped drop rate")
		}
	}
}

func TestSimpleNetworkPolicyClampsExcessiveDropRate(t *testing.T) {
	policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
		Latency:  time.Duration(1) * time.Millisecond,
		DropRate: 2.0,
	})
	for i := 0; i < 10; i++ {
		if !policy.ShouldDrop("a", "b", []byte{byte(i)}) {
			t.Fatal("expected drop with excessive clamped drop rate")
		}
	}
}

func TestNetworkPolicyDeterminism(t *testing.T) {
	run := func(runSeed int64) []bool {
		policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
			Latency:  time.Duration(3) * time.Millisecond,
			DropRate: 0.5,
		})
		results := make([]bool, 20)
		for i := 0; i < 20; i++ {
			results[i] = policy.ShouldDrop("a", "b", []byte{byte(i)})
		}
		return results
	}
	r1 := run(77)
	r2 := run(77)
	for i := 0; i < 20; i++ {
		if r1[i] != r2[i] {
			t.Fatalf("non-deterministic drop at i=%d: %v vs %v", i, r1[i], r2[i])
		}
	}
}

func TestFakeConnWithNetworkPolicyDrop(t *testing.T) {
	policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
		Latency:  time.Duration(1) * time.Millisecond,
		DropRate: 1.0,
	})

	client, server := NewFakeConnPairWithPolicy("c:1", "s:1", policy)

	n, err := client.Write([]byte("hello"))
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	if n != 5 {
		t.Fatalf("Write short: got %d, want 5", n)
	}

	// Message was dropped — no events scheduled.

	// Set a read deadline that's already past.
	server.SetReadDeadline(time.Now().Add(-time.Second))

	// Read should fail — message was dropped, nothing arrived.
	buf := make([]byte, 1024)
	_, err = server.Read(buf)
	if err == nil {
		t.Fatal("expected error reading from conn with dropped data")
	}
	if !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expected ErrDeadlineExceeded, got %v", err)
	}
}

func TestFakeConnWithNetworkPolicyDelivers(t *testing.T) {
	policy := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{
		Latency:  time.Duration(1) * time.Millisecond,
		DropRate: 0.0,
	})

	client, server := NewFakeConnPairWithPolicy("c:1", "s:1", policy)

	client.Write([]byte("hello"))

	buf := make([]byte, 1024)
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("got %q, want hello", string(buf[:n]))
	}
}

// latencySample is the shape evidence one draw sequence carries.
type latencySample struct {
	mean       float64 // sample mean, milliseconds
	atMostMean float64 // share of draws at or below the declared mean
	p95        int64   // nearest-rank 95th percentile, milliseconds
	max        int64   // largest draw, milliseconds
}

func sampleLatencies(draws []int64, mean int64) latencySample {
	sorted := append([]int64(nil), draws...)
	slices.Sort(sorted)
	var sum int64
	atMost := 0
	for _, d := range sorted {
		sum += d
		if d <= mean {
			atMost++
		}
	}
	return latencySample{
		mean:       float64(sum) / float64(len(sorted)),
		atMostMean: float64(atMost) / float64(len(sorted)),
		// Nearest rank: the ceil(0.95*n)-th smallest value.
		p95: sorted[(len(sorted)*95+99)/100-1],
		max: sorted[len(sorted)-1],
	}
}

// expLatencyLike reports whether a sample has the exponential shape
// LatencyDist=exp promises, from the distribution's own numbers: mean
// LatencyJitter, P(X <= mean) = 1-e^-1 = 0.632, the 95th percentile at
// -ln(0.05) = 2.996 means, and nothing beyond ExpLatencyCap means.
func expLatencyLike(s latencySample, mean int64) bool {
	m := float64(mean)
	return s.mean >= 0.975*m && s.mean <= 1.025*m &&
		s.atMostMean >= 0.61 && s.atMostMean <= 0.655 &&
		s.p95 >= 55 && s.p95 <= 65 &&
		s.max >= 0 && s.max <= int64(ExpLatencyCap)*mean
}

// TestSimpleNetworkPolicyExpLatencyShape pins the base policy's exponential
// draw against its normal default, which must fail the same assertions.
func TestSimpleNetworkPolicyExpLatencyShape(t *testing.T) {
	const (
		seed  = 7
		mean  = 20
		draws = 20000
	)
	read := func(dist LatencyDist) latencySample {
		policy := NewSimpleNetworkPolicy(seed, SimpleNetworkConfig{
			LatencyJitter: mean * time.Millisecond,
			LatencyDist:   dist,
		})
		sample := make([]int64, draws)
		for i := range sample {
			sample[i] = policy.Latency("a", "b", nil).Milliseconds()
		}
		return sampleLatencies(sample, mean)
	}
	exp := read(LatencyExp)
	if !expLatencyLike(exp, mean) {
		t.Fatalf("exp latency sample %+v is not exponential with mean %dms "+
			"(want mean 19.5..20.5, P(<=mean) 0.61..0.655, p95 55..65ms, max <= %dms)",
			exp, mean, ExpLatencyCap*mean)
	}
	t.Logf("exp latency: mean=%.2fms P(<=mean)=%.3f p95=%dms max=%dms over %d draws",
		exp.mean, exp.atMostMean, exp.p95, exp.max, draws)
	normal := read(LatencyNormal)
	if expLatencyLike(normal, mean) {
		t.Fatalf("normal latency passed the exponential assertions (%+v): the control does not discriminate", normal)
	}
	t.Logf("normal latency: mean=%.2fms P(<=mean)=%.3f p95=%dms max=%dms over %d draws",
		normal.mean, normal.atMostMean, normal.p95, normal.max, draws)
}

// latencyLog records the per-message delays the transport reports.
type latencyLog struct {
	mu  sync.Mutex
	obs []LatencyObs
}

func (l *latencyLog) OnWrite(WriteObs) {}

func (l *latencyLog) OnLatency(o LatencyObs) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.obs = append(l.obs, o)
}

func (l *latencyLog) snapshot() []LatencyObs {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]LatencyObs(nil), l.obs...)
}

// TestExpLatencyKeepsByteOrderAndTailWithTwoConns is the end-to-end contract:
// an exponential latency varies per message, so a later write can be drawn
// faster than an earlier one; the stream must still deliver each connection's
// bytes in write order. The delays LatencyObserver sees must carry the
// exponential's tail, not the normal's.
func TestExpLatencyKeepsByteOrderAndTailWithTwoConns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			base    = 5 * time.Millisecond
			mean    = 20 * time.Millisecond
			perConn = 1200
		)
		policy := NewSimpleNetworkPolicy(23, SimpleNetworkConfig{
			Latency:       base,
			LatencyJitter: mean,
			LatencyDist:   LatencyExp,
		})
		c1, s1 := NewFakeConnPairWithPolicy("c1", "s1", policy)
		c2, s2 := NewFakeConnPairWithPolicy("c2", "s2", policy)
		log := &latencyLog{}
		c1.SetTransportObserver(log)
		c2.SetTransportObserver(log)
		deliver := func(d time.Duration, fn func()) {
			if d > 0 {
				time.AfterFunc(d, fn)
				return
			}
			fn()
		}
		c1.deliver, c2.deliver = deliver, deliver
		defer func() {
			for _, c := range []*FakeConn{c1, c2, s1, s2} {
				_ = c.Close()
			}
			synctest.Wait() // let the closed conns' goroutines park before the bubble ends
		}()

		var want1, want2 bytes.Buffer
		for i := 0; i < perConn; i++ {
			p1 := fmt.Appendf(nil, "a%06d|", i)
			p2 := fmt.Appendf(nil, "b%06d|", i)
			if _, err := c1.Write(p1); err != nil {
				t.Fatalf("conn1 write %d: %v", i, err)
			}
			if _, err := c2.Write(p2); err != nil {
				t.Fatalf("conn2 write %d: %v", i, err)
			}
			want1.Write(p1)
			want2.Write(p2)
		}
		read := func(name string, c *FakeConn, want []byte) {
			got := make([]byte, len(want))
			if _, err := io.ReadFull(c, got); err != nil {
				t.Fatalf("%s read: %v", name, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s stream is reordered: an exponential draw let a later write overtake an earlier one", name)
			}
		}
		read("conn1", s1, want1.Bytes())
		read("conn2", s2, want2.Bytes())

		obs := log.snapshot()
		if len(obs) != 2*perConn {
			t.Fatalf("observer saw %d delays, want %d", len(obs), 2*perConn)
		}
		byConn := map[string]int{}
		delays := make([]int64, len(obs))
		for i, o := range obs {
			byConn[o.Conn]++
			delays[i] = o.DelayMs
			if o.DelayMs < base.Milliseconds() {
				t.Fatalf("delay %dms is below the %v base", o.DelayMs, base)
			}
			if o.DelayMs > (base + ExpLatencyCap*mean).Milliseconds() {
				t.Fatalf("delay %dms exceeds the base plus the %dx cap", o.DelayMs, ExpLatencyCap)
			}
		}
		if byConn["c1"] != perConn || byConn["c2"] != perConn {
			t.Fatalf("delays by connection = %v, want %d on each of c1 and c2", byConn, perConn)
		}
		// Above two means of extra delay is 13.5% of an exponential's mass and
		// 0% of a uniform jitter's; the band is ~8 standard errors wide.
		above := 0
		for _, d := range delays {
			if d > (base + 2*mean).Milliseconds() {
				above++
			}
		}
		if share := float64(above) / float64(len(delays)); share < 0.09 || share > 0.19 {
			t.Fatalf("%.3f of delays exceed base+2 means, want about 0.135", share)
		}
		// The 95th percentile sits near base + 3 means (-ln 0.05 = 2.996).
		slices.Sort(delays)
		p95 := delays[(len(delays)*95+99)/100-1]
		if want := (base + 3*mean).Milliseconds(); p95 < want-10 || p95 > want+10 {
			t.Fatalf("observed p95 = %dms, want about %dms (the exponential tail)", p95, want)
		}
		t.Logf("observed delays: n=%d p95=%dms max=%dms above-2-means=%.3f", len(delays), p95, delays[len(delays)-1], float64(above)/float64(len(delays)))
	})
}

const expLatencyChildEnv = "GODES_FAKE_EXP_LATENCY_CHILD"

// TestExpLatencySameSeedAcrossProcesses re-executes the test binary: the
// exponential draws come from the substream the seed names, not from process
// state.
func TestExpLatencySameSeedAcrossProcesses(t *testing.T) {
	draws := func() string {
		policy := NewSimpleNetworkPolicy(31, SimpleNetworkConfig{
			Latency:       5 * time.Millisecond,
			LatencyJitter: 20 * time.Millisecond,
			LatencyDist:   LatencyExp,
		})
		var b strings.Builder
		for i := 0; i < 256; i++ {
			fmt.Fprintf(&b, "%d,", policy.Latency("a", "b", nil).Milliseconds())
		}
		return b.String()
	}
	if os.Getenv(expLatencyChildEnv) == "1" {
		fmt.Println("EXPLAT=" + draws())
		return
	}
	want := draws()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		cmd := exec.Command(exe, "-test.run=^TestExpLatencySameSeedAcrossProcesses$", "-test.count=1")
		cmd.Env = append(os.Environ(), expLatencyChildEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child %d: %v\n%s", i, err, out)
		}
		got := ""
		for _, line := range strings.Split(string(out), "\n") {
			if s, ok := strings.CutPrefix(line, "EXPLAT="); ok {
				got = s
			}
		}
		if got != want {
			t.Fatalf("child %d drew %q, parent drew %q", i, got, want)
		}
	}
}
