//go:build integration

package fakenats

import (
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	natsjs "github.com/lawRathod/tasqueue/brokers/nats-js"
	natsio "github.com/nats-io/nats.go"
)

func TestFakeConnSatisfiesSeam(t *testing.T) {
	var _ natsjs.Conn = (*fakeConn)(nil)
	_ = newFakeConn() // structure probe: constructor must not panic
}

// claimRepeats runs fn once per repeat in a FRESH synctest bubble.
func claimRepeats(t *testing.T, repeats int, fn func(bt *testing.T)) {
	t.Helper()
	for i := 1; i <= repeats; i++ {
		synctest.Test(t, func(bt *testing.T) {
			fn(bt)
		})
	}
}

// fakeTeardown is the WP1-carry-forward bubble-exit idiom for clean (non- stalled) fake tests.
func fakeTeardown(f *fakeConn, subj string, releaseAll func()) func() {
	return func() {
		if releaseAll != nil {
			releaseAll()
		}
		f.Close()
		<-f.SubDone(subj)
		<-f.ReaperDone()
	}
}

func TestFakeConnDeliversExactlyOnce(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	synctest.Test(t, func(bt *testing.T) {
		f := newFakeConn()
		// Teardown (WP2): see fakeTeardown. There is no parked callback on
		// this path, so no release is needed.
		defer fakeTeardown(f, "jobs.q", nil)()

		var calls atomic.Int64
		arrive := make(chan *natsio.Msg, 1)
		finished := make(chan struct{}, 1)
		cb := func(m *natsio.Msg) {
			calls.Add(1)
			arrive <- m
			finished <- struct{}{}
		}
		if _, err := f.Subscribe("jobs.q", cb); err != nil {
			bt.Fatalf("Subscribe: %v", err)
		}

		// driver gate: subscription is registered before we publish
		<-f.Ready()

		ack, err := f.Publish("jobs.q", []byte("hello"))
		if err != nil {
			bt.Fatalf("Publish: %v", err)
		}
		if ack == nil {
			bt.Fatal("Publish returned nil ack on success")
		}

		// Blocks the test goroutine so the bubble scheduler runs the
		// delivery goroutine, which sends the msg then returns.
		m := <-arrive
		if calls.Load() != 1 {
			bt.Fatalf("want exactly 1 delivery, got %d", calls.Load())
		}
		if m.Subject != "jobs.q" {
			bt.Errorf("want subject jobs.q, got %q", m.Subject)
		}
		if string(m.Data) != "hello" {
			bt.Errorf("want data %q, got %q", "hello", string(m.Data))
		}

		<-finished
	})
}

func TestFakeConnSerialFIFOHeadOfLine(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	claimRepeats(t, 3, func(bt *testing.T) {
		f := newFakeConn()
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
		defer fakeTeardown(f, "jobs.q", releaseAll)()

		var calls atomic.Int64
		var first atomic.Bool // cb#1 parks on the release gate once
		arrive := make(chan struct{}, 1)
		order := make(chan string, 3) // serial invocation order
		cb := func(m *natsio.Msg) {
			calls.Add(1)
			order <- string(m.Data)
			if first.CompareAndSwap(false, true) {
				arrive <- struct{}{}
				<-release // worker busy: blocks (work <- msg.Data would hang)
			}
		}
		if _, err := f.Subscribe("jobs.q", cb); err != nil {
			bt.Fatalf("Subscribe: %v", err)
		}
		<-f.Ready()

		// Deliver #1 and wait until its callback is parked (worker busy).
		if _, err := f.Publish("jobs.q", []byte("1")); err != nil {
			bt.Fatalf("Publish[1]: %v", err)
		}
		<-arrive

		if _, err := f.Publish("jobs.q", []byte("2")); err != nil {
			bt.Fatalf("Publish[2]: %v", err)
		}
		if _, err := f.Publish("jobs.q", []byte("3")); err != nil {
			bt.Fatalf("Publish[3]: %v", err)
		}
		if got := f.Pending("jobs.q"); got != 2 {
			bt.Fatalf("head-of-line window: want Pending==2 (#2/#3 queued), got %d", got)
		}
		var delivers int
		for _, ev := range f.Events() {
			if ev.Kind != fakeEventDeliver {
				continue
			}
			delivers++
			if ev.Seq != 1 || string(ev.Data) != "1" {
				bt.Fatalf("head-of-line window: unexpected deliver of seq %d (%q); only #1 may be in its callback", ev.Seq, ev.Data)
			}
		}
		if delivers != 1 {
			bt.Fatalf("head-of-line window: want exactly 1 deliver event, got %d", delivers)
		}
		if got := calls.Load(); got != 1 {
			bt.Fatalf("head-of-line window: want 1 callback invocation, got %d", got)
		}

		// Release the worker: the serial goroutine drains the FIFO strictly
		// in publish order.
		releaseAll()
		got := []string{<-order, <-order, <-order}
		want := []string{"1", "2", "3"}
		if !slices.Equal(got, want) {
			bt.Fatalf("FIFO order after release: want %v, got %v", want, got)
		}
		if got := calls.Load(); got != 3 {
			bt.Fatalf("want 3 total callback invocations, got %d", got)
		}
	})
}

func TestFakeConnSlowConsumerDrop(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	claimRepeats(t, 3, func(bt *testing.T) {
		f := newFakeConnWith(fakeConfig{PendingMsgsLimit: 2})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
		defer fakeTeardown(f, "jobs.q", releaseAll)()

		var calls atomic.Int64
		var first atomic.Bool // cb#1 parks on the release gate once
		arrive := make(chan struct{}, 1)
		order := make(chan string, 4)
		cb := func(m *natsio.Msg) {
			calls.Add(1)
			order <- string(m.Data)
			if first.CompareAndSwap(false, true) {
				arrive <- struct{}{}
				<-release // in-flight: counts toward the limit until it returns
			}
		}
		if _, err := f.Subscribe("jobs.q", cb); err != nil {
			bt.Fatalf("Subscribe: %v", err)
		}
		<-f.Ready()

		// Deliver #1 and wait until its callback is parked in flight.
		if _, err := f.Publish("jobs.q", []byte("1")); err != nil {
			bt.Fatalf("Publish[1]: %v", err)
		}
		<-arrive

		for _, payload := range []string{"2", "3", "4"} {
			if _, err := f.Publish("jobs.q", []byte(payload)); err != nil {
				bt.Fatalf("Publish[%s]: %v", payload, err)
			}
		}
		if got := f.Pending("jobs.q"); got != 1 {
			bt.Fatalf("before release: want Pending==1 (only #2 queued behind in-flight #1), got %d", got)
		}
		if got := f.Dropped("jobs.q"); got != 2 {
			bt.Fatalf("before release: want Dropped==2 (#3/#4 dropped), got %d", got)
		}
		if got := calls.Load(); got != 1 {
			bt.Fatalf("before release: want 1 callback invocation (#1 in flight), got %d", got)
		}
		var dropEvents int
		for _, ev := range f.Events() {
			switch ev.Kind {
			case fakeEventDrop:
				dropEvents++
			case fakeEventDeliver:
				if ev.Seq != 1 {
					bt.Fatalf("before release: unexpected deliver of seq %d; only #1 may be in flight", ev.Seq)
				}
			}
		}
		if dropEvents != 2 {
			bt.Fatalf("before release: want 2 drop events in Events(), got %d", dropEvents)
		}

		// Release the worker: #1 returns and #2 is delivered exactly once, in
		// FIFO order. #3/#4 have no queued delivery and are never invoked.
		releaseAll()
		got := []string{<-order, <-order}
		want := []string{"1", "2"}
		if !slices.Equal(got, want) {
			bt.Fatalf("FIFO order after release: want %v, got %v", want, got)
		}
		if got := calls.Load(); got != 2 {
			bt.Fatalf("after release: want 2 invocations (#3/#4 NEVER invoked), got %d", got)
		}
		if got := f.Dropped("jobs.q"); got != 2 {
			bt.Fatalf("drops must persist after release: want Dropped==2, got %d", got)
		}
	})
}
