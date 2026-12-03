package nats

import (
	"fmt"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

const (
	// serverAddr is inside the space the seam simulates, so the server's bind and the client's dial
	// both land in the simulated transport without either knowing.
	serverAddr = "127.0.0.1:40000"
	// streamName and subject are the bench's one stream and subject.
	streamName = "BENCH"
	subject    = "bench.task"
	// consumerName is the durable consumer every run uses. Durable, so the run's redeliveries are the
	// system's own behaviour rather than a side effect of a new ephemeral consumer each time.
	consumerName = "worker"
)

// drain is how much VIRTUAL time the run gives the system to finish the published work before it stops waiting.
const drain = 60 * time.Second

// poll is the granularity of that wait.
const poll = time.Millisecond

// System is one NATS world: the real server, the real client, a stream, and a durable consumer.
type System struct {
	// runStart is the bubble's clock at run entry, for the run's own virtual duration.
	runStart time.Time
	cfg      Config
	srv      *natsserver.Server
	nc       *nats.Conn
	js       nats.JetStreamContext
	sub      *nats.Subscription

	mu        sync.Mutex
	published []string       // stream sequences this run published, in publish order
	delivered map[string]int // sequence -> deliveries observed (the system's NumDelivered)
	acked     map[string]int // sequence -> acknowledgements the bench sent
	refused   []string       // publish attempts the stream did not accept, by attempt number
	series    []runner.Sample
}

// sampleState records the queue's own levels at one instant.
func (s *System) sampleState(atMs int64) {
	s.mu.Lock()
	pending := len(s.published) - len(s.acked) // len(map) = distinct sequences acked at least once
	if pending < 0 {
		pending = 0
	}
	maxDeliveries, duplicateAcks := 0, 0
	for _, n := range s.delivered {
		if n > maxDeliveries {
			maxDeliveries = n
		}
	}
	for _, n := range s.acked {
		if n > 1 {
			duplicateAcks += n - 1
		}
	}
	refused := len(s.refused)
	s.mu.Unlock()
	s.series = append(s.series, runner.Sample{AtMs: atMs, Values: map[string]float64{
		"pending":        float64(pending),
		"max_deliveries": float64(maxDeliveries),
		"duplicate_acks": float64(duplicateAcks),
		"refused":        float64(refused),
	}})
}

// RegimeSamples is the series the regime channel reads.
func (s *System) RegimeSamples() []runner.Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]runner.Sample(nil), s.series...)
}

// Build is the ONE way this world comes up.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()
	if e.Net == nil {
		return nil, fmt.Errorf("nats: no net seam in this build (needs -tags dstnet and the overlay)")
	}

	s := &System{
		runStart:  time.Now(),
		cfg:       cfg,
		delivered: map[string]int{},
		acked:     map[string]int{},
	}
	// stop is the error-path teardown: whatever was started, stopped in the order Stop uses.
	stop := func() {
		if s.nc != nil {
			s.nc.Close()
		}
		if s.srv != nil {
			s.srv.Shutdown()
			s.srv.WaitForShutdown()
		}
	}

	s.srv = natsserver.New(&natsserver.Options{
		Host:      "127.0.0.1",
		Port:      40000,
		JetStream: true,
		StoreDir:  t.TempDir(),
		NoLog:     true,
		NoSigs:    true,
	})
	go s.srv.Start()
	if !s.srv.ReadyForConnections(30 * time.Second) {
		stop()
		return nil, fmt.Errorf("nats: the server never became ready")
	}

	nc, err := nats.Connect("nats://"+serverAddr, nats.NoReconnect(), nats.Timeout(10*time.Second))
	if err != nil {
		stop()
		return nil, fmt.Errorf("nats: connect: %w", err)
	}
	s.nc = nc
	js, err := nc.JetStream()
	if err != nil {
		stop()
		return nil, fmt.Errorf("nats: jetstream: %w", err)
	}
	s.js = js

	// Memory storage: this bench's default world has no file I/O, so `machine.io` has nothing to
	// delay here. That is a declared property of the world, not an accident (see Config).
	if _, err := js.AddStream(&nats.StreamConfig{
		Name:     streamName,
		Subjects: []string{subject},
		Storage:  nats.MemoryStorage,
	}); err != nil {
		stop()
		return nil, fmt.Errorf("nats: add stream: %w", err)
	}

	// Subscribe BEFORE publishing: the consumer has to exist for a message to be delivered to, and a
	// run that publishes into a stream nobody is reading measures something else entirely.
	opts := []nats.SubOpt{
		nats.Durable(consumerName),
		nats.ManualAck(),
		nats.BindStream(streamName),
		nats.MaxDeliver(cfg.MaxDeliver),
		nats.MaxAckPending(cfg.MaxAckPending),
	}
	if cfg.AckWaitMs > 0 {
		opts = append(opts, nats.AckWait(time.Duration(cfg.AckWaitMs)*time.Millisecond))
	}
	sub, err := js.SubscribeSync(subject, opts...)
	if err != nil {
		stop()
		return nil, fmt.Errorf("nats: subscribe: %w", err)
	}
	s.sub = sub

	return s, nil
}

// Offer is the ONE way this system is asked to do something: put a message in the stream.
func (s *System) Offer(payload string) error {
	ack, err := s.js.Publish(subject, []byte(payload))
	if err != nil {
		s.mu.Lock()
		s.refused = append(s.refused, fmt.Sprintf("%s: %v", payload, err))
		s.mu.Unlock()
		return nil
	}
	id := sequenceID(ack.Sequence)
	s.mu.Lock()
	s.published = append(s.published, id)
	s.mu.Unlock()
	return nil
}

// Drive publishes the run's messages and then waits on the virtual clock until either every message has been acknowledged or the drain window expires.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	gap := time.Duration(s.cfg.SpanMs) * time.Millisecond / time.Duration(max(1, s.cfg.Messages))

	consumerDone := make(chan struct{})
	var consumer sync.WaitGroup
	consumer.Add(1)
	go func() {
		defer consumer.Done()
		for {
			select {
			case <-consumerDone:
				return
			default:
			}
			msg, err := s.sub.NextMsg(poll)
			if err != nil {
				continue // nothing arrived within this poll: the deadline is the run's bound
			}
			s.ackOne(t, msg)
		}
	}()
	for i := 0; i < s.cfg.Messages; i++ {
		if i > 0 && gap > 0 {
			time.Sleep(gap)
		}
		if err := s.Offer(fmt.Sprintf("msg-%04d", i)); err != nil {
			close(consumerDone)
			consumer.Wait()
			return err
		}
		s.sampleState(time.Since(s.runStart).Milliseconds())
	}
	// The publish phase is over; let the consumer finish with what is already on the wire, then join it.
	if err := s.nc.Flush(); err != nil {
		close(consumerDone)
		consumer.Wait()
		return fmt.Errorf("nats: flush after publish: %w", err)
	}
	time.Sleep(poll)
	close(consumerDone)
	consumer.Wait()

	for waited := time.Duration(0); waited < drain && !s.drained(); waited += poll {
		// The drain half of the series, on a poll the loop already makes.
		s.sampleState(time.Since(s.runStart).Milliseconds())
		msg, err := s.sub.NextMsg(poll)
		if err != nil {
			continue // nothing arrived within this poll: keep waiting, the deadline is the bound
		}
		s.ackOne(t, msg)
	}

	if err := s.nc.Flush(); err != nil {
		return fmt.Errorf("nats: flush after drain: %w", err)
	}
	for waited := time.Duration(0); waited < drain && !s.systemClean(); waited += poll {
		time.Sleep(poll)
	}
	return nil
}

// systemClean reports whether the SERVER says the consumer holds nothing: no messages waiting to be delivered and no acknowledgements still in flight.
func (s *System) systemClean() bool {
	ci, err := s.js.ConsumerInfo(streamName, consumerName)
	if err != nil {
		return false
	}
	return ci.NumPending == 0 && ci.NumAckPending == 0
}

// record notes one delivery. The delivery count is the SYSTEM's (JetStream's own NumDelivered), not a
// bench-side tally, so a redelivery the checks see is a redelivery JetStream performed.
func (s *System) record(msg *nats.Msg) {
	id := idOf(msg)
	n := 1
	if meta, err := msg.Metadata(); err == nil {
		n = int(meta.NumDelivered)
	}
	s.mu.Lock()
	s.delivered[id] = n
	s.mu.Unlock()
}

// drained reports whether every published message has been acknowledged.
func (s *System) drained() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.published {
		if s.acked[id] == 0 {
			return false
		}
	}
	return true
}

// Describe names the world this seed drew, for the run's line.
func (s *System) Describe() string {
	return fmt.Sprintf("%s storage=memory server=%s", s.cfg, s.srv.Addr())
}

// Stop tears the world down explicitly, after the checks and before the settle.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	_ = s.nc.Flush()
	if s.sub != nil {
		if err := s.sub.Unsubscribe(); err != nil {
			t.Logf("NATS unsubscribe: %v", err)
		}
	}
	s.nc.Close()
	s.srv.Shutdown()
	s.srv.WaitForShutdown()
}

// sequenceID is the entity id: the stream sequence the server assigned, which is the identity the
// server itself reports.
func sequenceID(seq uint64) string { return fmt.Sprintf("seq-%d", seq) }

// idOf reads a delivered message's entity id from its own metadata.
func idOf(msg *nats.Msg) string {
	if meta, err := msg.Metadata(); err == nil {
		return sequenceID(meta.Sequence.Stream)
	}
	return "seq-unknown"
}

// Summary is what only this bench can read: its own counts. The runner records the identity, the world,
// the fault engagement and the verdicts; this is the evidence those verdicts were read from.
func (s *System) Summary() map[string]any {
	published, delivered, acked := s.snapshot()
	return map[string]any{
		"virtual_ms": time.Since(s.runStart).Milliseconds(),
		"published":  len(published),
		"delivered":  len(delivered),
		"acked":      len(acked),
		"refused":    len(s.refusedCount()),
	}
}

// ackOne records a delivery and acknowledges it. An ack that could not be sent is itself evidence: the
// message will be redelivered and the duplicate-ack check will see the second one.
func (s *System) ackOne(t *testing.T, msg *nats.Msg) {
	t.Helper()
	s.record(msg)
	if err := msg.Ack(); err != nil {
		t.Logf("NATS ack failed id=%s: %v", idOf(msg), err)
		return
	}
	s.mu.Lock()
	s.acked[idOf(msg)]++
	s.mu.Unlock()
}
