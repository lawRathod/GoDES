package seam

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

func TestFractionalDropPolicyDrawsPerMessage(t *testing.T) {
	const (
		writes = 600
		rate   = 10 // 1%
	)
	sched, err := faults.New(3, 0, faults.Fault{
		Site: faults.SiteWrite, Kind: faults.Drop, Rate: rate,
	})
	if err != nil {
		t.Fatalf("faults.New: %v", err)
	}
	p := newSchedulePolicy(Config{Schedule: sched})
	if p == nil {
		t.Fatal("a declared schedule produced no policy")
	}

	drops := 0
	for i := 0; i < writes; i++ {
		if p.ShouldDrop("client", "server", []byte("x")) {
			drops++
		}
	}
	cov := sched.Coverage()
	if len(cov) != 1 {
		t.Fatalf("want one coverage row, got %d", len(cov))
	}
	t.Logf("FRACTIONAL writes=%d dropped=%d reached=%v fired=%d", writes, drops, cov[0].Reached, cov[0].Fired)
	if drops == 0 {
		t.Fatalf("a 1%% drop over %d messages took no decision: the draw never bit", writes)
	}
	if drops > 40 {
		t.Fatalf("a 1%% draw dropped %d of %d: the rate is not honoured", drops, writes)
	}
	if int(cov[0].Fired) != drops {
		t.Fatalf("coverage fired=%d disagrees with the decisions taken (%d)", cov[0].Fired, drops)
	}
}

// TestFractionalMagnitudeScalesLatency is the other half: a magnitude at a fractional rate applies
// to a share of messages, which is what makes "5ms on 30% of messages" expressible.
func TestFractionalMagnitudeScalesLatency(t *testing.T) {
	sched, err := faults.New(5, 0, faults.Fault{
		Site: faults.SiteWrite, Kind: faults.Delay, Rate: 500, Offset: 7 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("faults.New: %v", err)
	}
	p := newSchedulePolicy(Config{Schedule: sched})
	scaled, plain := 0, 0
	for i := 0; i < 400; i++ {
		if got := p.Latency("client", "server", []byte("x")); got > 0 {
			scaled++
		} else {
			plain++
		}
	}
	t.Logf("FRACTIONALMAG scaled=%d plain=%d", scaled, plain)
	if scaled == 0 || plain == 0 {
		t.Fatalf("a 50%% magnitude gave scaled=%d plain=%d: not a share", scaled, plain)
	}
}
