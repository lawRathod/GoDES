package temporal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	sdkclient "go.temporal.io/sdk/client"
	sdklog "go.temporal.io/sdk/log"
	sdktemporal "go.temporal.io/sdk/temporal"
	sdkworker "go.temporal.io/sdk/worker"
	"go.temporal.io/server/common/cluster"
	"go.temporal.io/server/common/config"
	"go.temporal.io/server/common/dynamicconfig"
	serverlog "go.temporal.io/server/common/log"
	"go.temporal.io/server/common/membership/static"
	"go.temporal.io/server/common/metrics"
	metricstest "go.temporal.io/server/common/metrics/metricstest"
	sqliteplugin "go.temporal.io/server/common/persistence/sql/sqlplugin/sqlite"
	"go.temporal.io/server/common/primitives"
	"go.temporal.io/server/schema/sqlite"
	servertemporal "go.temporal.io/server/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

const (
	// taskQueue is the queue every workflow is started on and the worker polls.
	taskQueue = "temporal"
	// DefaultNamespace is the namespace the server pre-creates before anything dials.
	DefaultNamespace = "default"
	maxRuns          = 4096

	// serverNode labels the goroutines the Temporal server's services start.
	// All of the services run in one process and are started by one call, so
	// they share a node: splitting them would change the process topology,
	// which is a scheduling change, not an identity one.
	serverNode = "temporal-server"
	// workerNode labels the SDK worker, the client-side process that polls the
	// server. It is a different simulated host, so it is a different node.
	workerNode = "temporal-worker"
)

// runSeq numbers runs in this process, so each has its own ledger token.
var runSeq atomic.Uint64

// runOutcome is what one run's reader reports.
type runOutcome struct {
	// id is the workflow ID this outcome belongs to.
	id       string
	measured int64
	class    string
	// closedAtMs is when the completion RPC returned, in milliseconds from the start of the
	// run: this run's own place in the recovery tail.
	closedAtMs int64
}

// workerRetryEvery is how often a restarted worker retries its connection, modelling a container
// runtime's restart loop.
const workerRetryEvery = 250 * time.Millisecond

// RestartRecord is what the run observed of one restart episode: when the worker's connection died, when a new one came back, and the error if it never did.
type RestartRecord struct {
	// AtMs and PauseMs are the episode the world asked for, repeated here so the record can be
	// read without joining it back to the world.
	AtMs    int64
	PauseMs int64
	// DiedAtMs is when the worker's connection was closed, from the start of the run.
	DiedAtMs int64
	// BackAtMs is when a new worker was polling again, from the start of the run.
	BackAtMs int64
	// Attempts is how many start attempts failed before the worker came back; Done is whether it
	// came back at all; Err keeps the last failure even when a later attempt succeeded.
	Attempts int
	// Done is whether the world got its worker back for this episode.
	Done bool
	// Err is why it did not, when it did not.
	Err string
}

const (
	// FrontendAddress is the frontend's gRPC address: what the SDK client dials.
	FrontendAddress = "127.0.0.1:7233"
	HistoryAddress  = "127.0.0.1:7234"
	// MatchingAddress is the matching service's gRPC address.
	MatchingAddress = "127.0.0.1:7235"
	WorkerAddress   = "127.0.0.1:7239"
	// DownstreamAddress is the downstream service's address in the multi-node
	// layout. It is a plain TCP listener on the simulated loopback, which is
	// how the activity reaches a service on another node.
	DownstreamAddress = "127.0.0.1:7240"
	// FrontendTarget is FrontendAddress in the SDK's passthrough form, so the
	// client dials the address instead of resolving a scheme.
	FrontendTarget = "passthrough:///" + FrontendAddress
	// localBroadcastAddress is the address membership and the frontend bind on.
	localBroadcastAddress = "127.0.0.1"
)

// System is one Temporal world: the server, one worker, one client, and the run's record.
type System struct {
	cfg       Config
	behaviour Workload
	seed      int64
	// runDir is Env.RunDir: this run's own directory under the record root, EMPTY when the run was not
	// recorded. The ledger sidecar is written there and nowhere else; see writeItems.
	runDir string
	// token identifies this run's evidence; see Ledger.
	token         string
	progressLines [][]byte
	server        servertemporal.Server
	capture       *metricstest.CaptureHandler
	captured      *metricstest.Capture
	client        sdkclient.Client
	worker        sdkworker.Worker
	// dsn is the store this world runs on, base its server configuration, and newSrv the factory a
	// server restart uses to build the second instance over the same store and metrics capture.
	dsn    storeSpec
	base   *config.Config
	newSrv func() (servertemporal.Server, error)
	// serverMu guards server, which a server restart swaps while the run is in progress.
	serverMu sync.Mutex
	// dc is the server's dynamic-config client. A DynamicWindow changes a key through it, and a server restart
	// reuses the same client so the lifts a run already made survive the restart.
	dc       *switchableDC
	wclient  sdkclient.Client
	workerMu sync.Mutex
	slotsPct int
	// pollersOverride, when > 0, is the poller count a poller window has in effect. Also read by startWorker,
	// for the same reason: the SDK fixes pollers at Start.
	pollersOverride int
	// restarts is each episode's progress, recorded whether or not it completed.
	restarts []RestartRecord
	// serverRec is the server restart's progress, recorded the same way.
	serverRec RestartRecord
	// metricsDumped records that the one-shot metric-name dump has already been taken.
	metricsDumped bool
	historyDumped bool
	history       HistoryCounts
	// store is what the durable store still held when the run ended, and storeSettled the same
	// read again after TEMPORAL_STORE_SETTLE_MS -- empty when the settle was not asked for.
	store        StoreCounts
	storeAtStop  StoreCounts
	storeMid     StoreCounts
	storeMidRead bool
	storeSettled StoreCounts
	settleUsed   bool
	// statusByID is each started run's status as the server reported it in reconcile, which the
	// store read uses to decide whether a residual row belongs to a finished execution.
	statusByID map[string]enumspb.WorkflowExecutionStatus
	closeMs    []int64
	// downstreamLn is the multi-node downstream service's listener, nil when
	// the service is in-process (the single layout).
	downstreamLn net.Listener

	runStart time.Time
	// stopAt is the instant offering stopped. Every run's close time is recorded against it,
	// which is what turns "how long did the tail last" into a number rather than a shrug.
	stopAt time.Time
	// arrival is the inter-arrival jitter's own substream, so the pacing cannot move
	// when a program's draws change.
	arrival       seed.RNG
	arrivalGaps   []int64
	arrivalAt     []int64
	arrivalTarget int64
	runEndMs      int64
	// schedHandle is arm R4's Schedule; schedErr records that it could not be created, and s.schedule is its
	// evidence block (action counters + the ledger's count from that source).
	schedHandle sdkclient.ScheduleHandle
	schedErr    string
	schedule    map[string]any
	// retryRuns are the caller-retry generations' runs (arm R3). They are kept OUT of s.runs, which is what
	// inFlight() and the fate comparison are defined over; they are read for their activity timings only.
	retryRuns []sdkclient.WorkflowRun
	// retryJitter is a SEPARATE seeded stream for the caller's retry jitter (arm R3-backoff), so adding jitter
	// cannot change what the world draws for arrivals -- an arm must not perturb the axis it is compared on.
	retryJitter seed.RNG
	window      runner.RegimeWindow

	// The state series. stopIndex marks where offering stopped: samples after it are the
	// drain and are excluded from the regime judgement.
	samples   []runner.Sample
	stopIndex int
	// gapDone is set once the world's pause in offering has elapsed; subGap records that work was
	// actually withheld, so a run whose gap fell outside the window cannot read as one that had it.
	gapDone   bool
	subGap    []bool
	ambiguous []string
	// drainExhausted says the drain ended at its CEILING with work still in flight.
	drainExhausted bool
	backlogSeen    bool
	backlogLast    float64
	backlogPeak    float64
	backlogGauge   gaugeRead
	pendingGauge   gaugeRead
	pendingLast    float64
	prevTotal      uint64
	prevAtMs       int64
	havePrev       bool
	prevStarted    int
	prevSuccesses  int
	prevAttempts   int

	runs                []sdkclient.WorkflowRun
	callerMu            sync.Mutex
	callerStarted       int
	callerResubmissions int
	callerRejected      int
	callerKilled        int
	callerPending       int
	callerByGen         []int
	callerExecs         []callerExec
	// successes counts workflows whose completion RPC returned successfully: the goodput the
	// state series reports as a per-sample bucket.
	successes int
	// done carries one outcome per finished run; finished counts the ones already FOLDED into
	// s.outcomes, which is how the drain knows what is still in flight even after a fold.
	done     chan runOutcome
	finished int
	// slow is the few slowest executions, with the facts that explain them.
	slowMu sync.Mutex
	slow   []slowestExec
	// outcomes is each run's fate by workflow ID, so the agreement check can compare the
	// client's view with the server's rather than only counting them.
	outcomes map[string]runOutcome
	res      *Result
}

// Build is the one way this world comes up: server constructed, namespace
// created, server started, client dialled, worker polling.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if e.Net != nil {
		e.Net.DeclareHost("version-info.temporal.io")
	}
	if cfg.TransportSim && e.Net != nil {
		// The transport choice proper: every loopback connection becomes a channel-backed, durably-blocked
		// connection, so socket readiness stops being a kernel input.
		e.Net.DeclareLoopback()
	} else if e.Net != nil {
		e.Net.AllowKernelLoopback()
		l, err := net.Listen("tcp", FrontendAddress)
		if err != nil {
			return nil, fmt.Errorf("temporal: transport=real: %s must be free for a kernel listener: %w", FrontendAddress, err)
		}
		_ = l.Close()
	}
	if cfg.Layout == LayoutMulti {
		// The multi layout is a network topology, so a real kernel loopback
		// would make every link fault inert while the record still claimed the
		// node was cut. Refuse the combination instead.
		if !cfg.TransportSim {
			return nil, fmt.Errorf("temporal: layout=multi needs the simulated transport (pins may not say transport=real)")
		}
		// Every service host has a disk. The service's own durable state is the
		// shared SQLite store (which is embedded and has no network form), but
		// the mount is the durability boundary a scheduled crash needs, and it
		// is where a service's local files would live.
		for _, node := range multiNodeNames() {
			if _, err := e.Mount(node); err != nil {
				return nil, fmt.Errorf("temporal: layout=multi: mount %s: %w", node, err)
			}
		}
	}
	behaviour, ok := lookupWorkload(cfg.Workload)
	if !ok {
		// Validate already refused an unknown name; this is the belt.
		return nil, fmt.Errorf("temporal: unknown workload %q", cfg.Workload)
	}
	token := fmt.Sprintf("run-%d", runSeq.Add(1))
	resetLedger(token)
	// The downstream arm's service is reset here with the ledger, for the same reason: one bubble per process
	// means the hub is this run's, and a late attempt from the previous run must find a token that is not its own.
	if cfg.Workload == workloadDownstream {
		downstreamHub = newDownstreamSim(token, cfg.Downstream.withDefaults(), e.Seed)
	}

	spec, err := storeDSN(e.Seed, cfg.StoreOnDisk, token)
	if err != nil {
		return nil, err
	}
	base := buildBaseConfig(e.Seed, spec, cfg.historyShards(), cfg.ScheduleEveryMs > 0 || cfg.Layout == LayoutMulti)
	if cfg.StoreOnDisk {
		if err := sqlite.SetupSchema(base.Persistence.DataStores[sqliteplugin.PluginName].SQL); err != nil {
			return nil, fmt.Errorf("temporal: set up store schema: %w", err)
		}
	}
	srv, capture, dc, err := newServer(base, cfg)
	if err != nil {
		return nil, err
	}

	ns, err := sqlite.NewNamespaceConfig(
		base.ClusterMetadata.CurrentClusterName, DefaultNamespace, false, nil)
	if err != nil {
		return nil, fmt.Errorf("temporal: namespace config: %w", err)
	}
	if err := sqlite.CreateNamespaces(
		base.Persistence.DataStores[sqliteplugin.PluginName].SQL, ns); err != nil {
		return nil, fmt.Errorf("temporal: create namespace: %w", err)
	}
	var startErr error
	if cfg.Layout == LayoutMulti {
		// The group labels each service's own server; an outer server label
		// would leave a stray node holding whatever the group started itself.
		startErr = srv.Start()
	} else {
		runner.WithNode(serverNode, func() { startErr = srv.Start() })
	}
	if startErr != nil {
		return nil, fmt.Errorf("temporal: start server: %w", startErr)
	}

	c, err := sdkclient.NewLazyClient(sdkclient.Options{
		HostPort:  FrontendTarget,
		Namespace: DefaultNamespace,
		ConnectionOptions: sdkclient.ConnectionOptions{
			DialOptions: []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())},
		},
	})
	if err != nil {
		_ = srv.Stop()
		return nil, fmt.Errorf("temporal: client: %w", err)
	}

	readyCtx, cancelReady := context.WithTimeout(context.Background(), 30*time.Second)
	err = waitFrontend(readyCtx, c)
	cancelReady()
	if err != nil {
		c.Close()
		_ = srv.Stop()
		return nil, fmt.Errorf("temporal: %w", err)
	}
	var downstreamLn net.Listener
	if cfg.Layout == LayoutMulti && cfg.Workload == workloadDownstream {
		downstreamLn, err = startDownstreamService()
		if err != nil {
			c.Close()
			_ = srv.Stop()
			return nil, err
		}
		if d := downstreamFor(token); d != nil {
			d.remote = true
		}
	}

	s := &System{
		cfg:       cfg,
		behaviour: behaviour,
		seed:      e.Seed,
		// The run's own directory, EMPTY when nothing is recording. Carried here because the ledger
		// sidecar is written at the end of Drive, long after Env is out of scope.
		runDir:       e.RunDir,
		token:        token,
		dsn:          spec,
		base:         base,
		newSrv:       func() (servertemporal.Server, error) { return newServerForLayout(base, cfg, capture, dc) },
		dc:           dc,
		server:       srv,
		capture:      capture,
		captured:     capture.StartCapture(),
		client:       c,
		runStart:     time.Now(),
		downstreamLn: downstreamLn,
		arrival:      seed.NewSubstreamRNG(uint64(e.Seed), "temporal.arrival"),
		retryJitter:  seed.NewSubstreamRNG(uint64(e.Seed), "temporal.caller_retry"),
	}
	if err := s.startWorker(); err != nil {
		if downstreamLn != nil {
			_ = downstreamLn.Close()
		}
		c.Close()
		_ = srv.Stop()
		return nil, err
	}
	if e.Schedule != nil {
		s.window = runner.RegimeWindowOf(e.Schedule)
	}
	return s, nil
}

// startWorker brings up the WORKER's own client and pollers.
type quietSDKLog struct{}

func (quietSDKLog) Debug(string, ...interface{}) {}
func (quietSDKLog) Info(string, ...interface{})  {}
func (quietSDKLog) Warn(string, ...interface{})  {}
func (quietSDKLog) Error(string, ...interface{}) {}

var _ sdklog.Logger = quietSDKLog{}

func (s *System) startWorker() error {
	wc, err := sdkclient.NewLazyClient(sdkclient.Options{
		HostPort:  FrontendTarget,
		Namespace: DefaultNamespace,
		// Silence the SDK's default logger: see quietSDKLog.
		Logger: quietSDKLog{},
		ConnectionOptions: sdkclient.ConnectionOptions{
			DialOptions: []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())},
		},
	})
	if err != nil {
		return fmt.Errorf("temporal: worker client: %w", err)
	}
	pollers := 2
	if s.cfg.Pollers > 0 {
		pollers = s.cfg.Pollers
	}
	s.workerMu.Lock()
	if s.pollersOverride > 0 {
		pollers = s.pollersOverride
	}
	s.workerMu.Unlock()
	wopts := sdkworker.Options{
		MaxConcurrentWorkflowTaskPollers: pollers,
		MaxConcurrentActivityTaskPollers: pollers,
	}
	if s.cfg.WorkflowTaskConcurrency > 0 {
		wopts.MaxConcurrentWorkflowTaskExecutionSize = s.cfg.WorkflowTaskConcurrency
	}
	if s.cfg.StickyScheduleToStartMs > 0 {
		// The window a dispatched task waits on a dead worker's sticky queue. Zero keeps the SDK's 5 s.
		wopts.StickyScheduleToStartTimeout = time.Duration(s.cfg.StickyScheduleToStartMs) * time.Millisecond
	}
	if s.cfg.ActivityConcurrency > 0 {
		s.workerMu.Lock()
		pct := s.slotsPct
		s.workerMu.Unlock()
		wopts.MaxConcurrentActivityExecutionSize = scaledSlots(s.cfg.ActivityConcurrency, pct)
	}
	w := sdkworker.New(wc, taskQueue, wopts)
	s.behaviour.Register(w)
	var startErr error
	runner.WithNode(workerNode, func() { startErr = w.Start() })
	if startErr != nil {
		wc.Close()
		return fmt.Errorf("temporal: start worker: %w", startErr)
	}
	s.workerMu.Lock()
	s.wclient, s.worker = wc, w
	s.workerMu.Unlock()
	return nil
}

// killWorker is the stop half of a restart, as the SERVER experiences it: the pollers' connection goes away and the poll streams die with it.
func (s *System) killWorker() {
	s.workerMu.Lock()
	wc, w := s.wclient, s.worker
	s.wclient, s.worker = nil, nil
	s.workerMu.Unlock()
	if wc != nil {
		wc.Close()
	}
	if w != nil {
		go w.Stop()
	}
}

// runCapacityWindows applies the world's capacity windows: the worker keeps serving, at a scaled slot count, for the window's length.
func (s *System) runCapacityWindows(ctx context.Context) {
	for _, w := range s.cfg.CapacityWindows {
		if s.cfg.ActivityConcurrency <= 0 {
			continue // no configured bound: nothing to scale
		}
		if !sleepUntil(ctx, s.runStart.Add(time.Duration(w.AtMs)*time.Millisecond)) {
			return
		}
		s.setSlotsPct(w.Pct)
		s.bounceWorker(ctx)
		if !sleepUntil(ctx, s.runStart.Add(time.Duration(w.AtMs+w.DurMs)*time.Millisecond)) {
			return
		}
		s.setSlotsPct(100)
		s.bounceWorker(ctx)
	}
}

// runPollerWindows stages the poller count: the "bring the pollers back gradually" remedy. It bounces the worker
// like a capacity window does, and for the same reason (the SDK fixes the count at Start).
func (s *System) runPollerWindows(ctx context.Context) {
	for _, w := range s.cfg.PollerWindows {
		if !sleepUntil(ctx, s.runStart.Add(time.Duration(w.AtMs)*time.Millisecond)) {
			return
		}
		s.workerMu.Lock()
		s.pollersOverride = w.Pollers
		s.workerMu.Unlock()
		s.bounceWorker(ctx)
		if !sleepUntil(ctx, s.runStart.Add(time.Duration(w.AtMs+w.DurMs)*time.Millisecond)) {
			return
		}
		s.workerMu.Lock()
		s.pollersOverride = 0
		s.workerMu.Unlock()
		s.bounceWorker(ctx)
	}
}

// runDynamicWindows lifts (or lowers) a server setting at a virtual instant: the classification test.
func (s *System) runDynamicWindows(ctx context.Context) {
	for _, w := range s.cfg.DynamicWindows {
		if !sleepUntil(ctx, s.runStart.Add(time.Duration(w.AtMs)*time.Millisecond)) {
			return
		}
		s.dc.Set(dynamicconfig.MakeKey(w.Key), w.Value)
	}
}

func (s *System) setSlotsPct(pct int) {
	s.workerMu.Lock()
	s.slotsPct = pct
	s.workerMu.Unlock()
}

func (s *System) bounceWorker(ctx context.Context) {
	s.killWorker()
	for {
		if err := s.startWorker(); err == nil {
			return
		}
		if !sleepUntil(ctx, time.Now().Add(workerRetryEvery)) {
			return
		}
	}
}

// runRestarts applies the world's restart schedule: the worker dies at each episode's AtMs and a new one starts PauseMs later.
func (s *System) runRestarts(ctx context.Context) {
	for _, r := range s.cfg.Restarts {
		if !sleepUntil(ctx, s.runStart.Add(time.Duration(r.AtMs)*time.Millisecond)) {
			return
		}
		rec := RestartRecord{
			AtMs:     r.AtMs,
			PauseMs:  r.PauseMs,
			DiedAtMs: time.Since(s.runStart).Milliseconds(),
		}
		s.killWorker()
		if r.PauseMs > 0 && !sleepUntil(ctx, s.runStart.Add(time.Duration(r.AtMs+r.PauseMs)*time.Millisecond)) {
			rec.Err = "the run ended while the worker was down"
			s.restarts = append(s.restarts, rec)
			return
		}
		for {
			err := s.startWorker()
			if err == nil {
				break
			}
			rec.Err = shortText(err.Error())
			rec.Attempts++
			if !sleepUntil(ctx, time.Now().Add(workerRetryEvery)) {
				s.restarts = append(s.restarts, rec)
				return
			}
		}
		rec.BackAtMs = time.Since(s.runStart).Milliseconds()
		rec.Done = true
		rec.Err = ""
		s.restarts = append(s.restarts, rec)
	}
}

func (s *System) runServerRestart(ctx context.Context) {
	r := s.cfg.ServerRestart
	if !sleepUntil(ctx, s.runStart.Add(time.Duration(r.AtMs)*time.Millisecond)) {
		return
	}
	s.serverRec.DiedAtMs = time.Since(s.runStart).Milliseconds()

	s.serverMu.Lock()
	srv := s.server
	s.server = nil
	s.serverMu.Unlock()
	if srv != nil {
		if err := srv.Stop(); err != nil {
			s.serverRec.Err = "stop: " + shortText(err.Error())
		}
	}
	if r.PauseMs > 0 && !sleepUntil(ctx, s.runStart.Add(time.Duration(r.AtMs+r.PauseMs)*time.Millisecond)) {
		s.serverRec.Err = "the run ended with the server down"
		return
	}

	next, err := s.newSrv()
	if err != nil {
		s.serverRec.Err = "build: " + shortText(err.Error())
		return
	}
	var startErr error
	if s.cfg.Layout == LayoutMulti {
		startErr = next.Start()
	} else {
		runner.WithNode(serverNode, func() { startErr = next.Start() })
	}
	if startErr != nil {
		s.serverRec.Err = "start: " + shortText(startErr.Error())
		return
	}
	s.serverMu.Lock()
	s.server = next
	s.serverMu.Unlock()
	s.serverRec.BackAtMs = time.Since(s.runStart).Milliseconds()
	s.serverRec.Done = true
}

// sleepUntil waits for an instant on the run's clock, reporting false if the run ended first.
func sleepUntil(ctx context.Context, at time.Time) bool {
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type switchableDC struct {
	mu sync.RWMutex
	m  dynamicconfig.StaticClient
}

func (c *switchableDC) GetValue(key dynamicconfig.Key) []dynamicconfig.ConstrainedValue {
	c.mu.RLock()
	v, ok := c.m[key]
	c.mu.RUnlock()
	if !ok {
		return nil
	}
	if cvs, isConstrained := v.([]dynamicconfig.ConstrainedValue); isConstrained {
		return cvs
	}
	return []dynamicconfig.ConstrainedValue{{Value: v}}
}

// Set changes one key. Called from the window runner, never from the offering loop.
func (c *switchableDC) Set(key dynamicconfig.Key, val any) {
	c.mu.Lock()
	c.m[key] = val
	c.mu.Unlock()
}

func newServer(base *config.Config, cfg Config) (servertemporal.Server, *metricstest.CaptureHandler, *switchableDC, error) {
	capture := metricstest.NewCaptureHandler()
	dc := &switchableDC{m: dynamicconfig.StaticClient{}}
	srv, err := newServerForLayout(base, cfg, capture, dc)
	if err != nil {
		return nil, nil, nil, err
	}
	return srv, capture, dc, nil
}

// newServerForLayout builds the server a world's layout asks for: one server
// for every service (single), or one server per service on its own node
// (multi). A server restart uses the same choice, so a multi-layout restart
// rebuilds the whole group.
func newServerForLayout(base *config.Config, cfg Config, capture *metricstest.CaptureHandler, dc *switchableDC) (servertemporal.Server, error) {
	if cfg.Layout == LayoutMulti {
		return newServerGroup(base, cfg, capture, dc)
	}
	return newServerWith(base, cfg, capture, dc)
}

func newServerWith(base *config.Config, cfg Config, capture *metricstest.CaptureHandler, switchDC *switchableDC) (servertemporal.Server, error) {
	hosts := map[primitives.ServiceName]static.Hosts{
		primitives.FrontendService: static.SingleLocalHost(FrontendAddress),
		primitives.HistoryService:  static.SingleLocalHost(HistoryAddress),
		primitives.MatchingService: static.SingleLocalHost(MatchingAddress),
		primitives.WorkerService:   static.SingleLocalHost(WorkerAddress),
	}
	applyDynamicConfig(switchDC, cfg)
	dc := switchDC.m

	srv, err := servertemporal.NewServer(
		servertemporal.WithConfig(base),
		servertemporal.ForServices(servicesFor(cfg)),
		servertemporal.WithStaticHosts(hosts),
		servertemporal.WithDynamicConfigClient(dc),
		servertemporal.WithCustomMetricsHandler(metrics.Handler(capture)),
		// The server's own logger prints every startup step; a bench run would be
		// unreadable and the record is the evidence, not the log.
		servertemporal.WithLogger(serverlog.NewNoopLogger()),
	)
	if err != nil {
		return nil, fmt.Errorf("temporal: construct server: %w", err)
	}
	return srv, nil
}

// applyDynamicConfig writes the bench's dynamic-config keys into the run's
// shared client. Both layouts call it: a multi-layout service must see the same
// backlog cadence and workflow-task timeout the single layout's one server did.
func applyDynamicConfig(switchDC *switchableDC, cfg Config) {
	dc := switchDC.m
	dc[dynamicconfig.ForceSearchAttributesCacheRefreshOnRead.Key()] = true
	if _, pinned := cfg.DynamicConfig["matching.backlogMetricsEmitInterval"]; !pinned {
		dc[dynamicconfig.MakeKey("matching.backlogMetricsEmitInterval")] =
			time.Duration(cfg.sampleEveryMs()) * time.Millisecond
	}
	if cfg.WorkflowTaskTimeoutMs > 0 {
		dc[dynamicconfig.MakeKey("history.defaultWorkflowTaskTimeout")] =
			time.Duration(cfg.WorkflowTaskTimeoutMs) * time.Millisecond
	}
	keys := make([]string, 0, len(cfg.DynamicConfig))
	for k := range cfg.DynamicConfig {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		dc[dynamicconfig.MakeKey(k)] = cfg.DynamicConfig[k]
	}
}

// buildBaseConfig is the server's configuration: in-memory SQLite, three services on the fixed loopback addresses above, no archival, no ringpop.
func buildBaseConfig(seed int64, spec storeSpec, shards int, scheduleArm bool) *config.Config {
	sqliteConfig := config.SQL{
		PluginName:        sqliteplugin.PluginName,
		DatabaseName:      spec.name,
		ConnectAttributes: spec.attrs,
	}

	serviceFor := func(addr string) config.Service {
		return config.Service{
			RPC: config.RPC{
				GRPCPort:        portOf(addr),
				MembershipPort:  0,
				BindOnLocalHost: false,
				BindOnIP:        hostOf(addr),
			},
		}
	}
	historyService := serviceFor(HistoryAddress)
	matchingService := serviceFor(MatchingAddress)
	frontendService := serviceFor(FrontendAddress)
	workerService := serviceFor(WorkerAddress)

	return &config.Config{
		Global: config.Global{
			Membership: config.Membership{
				MaxJoinDuration:  30 * time.Second,
				BroadcastAddress: localBroadcastAddress,
			},
			PProf: config.PProf{Port: 0},
			Metrics: &metrics.Config{
				Prometheus: &metrics.PrometheusConfig{
					ListenAddress: localBroadcastAddress + ":0",
					HandlerPath:   "/metrics",
					Framework:     metrics.FrameworkOpentelemetry,
				},
			},
		},
		Persistence: config.Persistence{
			DefaultStore:     sqliteplugin.PluginName,
			VisibilityStore:  sqliteplugin.PluginName,
			NumHistoryShards: int32(shards),
			DataStores: map[string]config.DataStore{
				sqliteplugin.PluginName: {SQL: &sqliteConfig},
			},
		},
		ClusterMetadata: &cluster.Config{
			EnableGlobalNamespace:    false,
			FailoverVersionIncrement: 10,
			MasterClusterName:        "active",
			CurrentClusterName:       "active",
			ClusterInformation: map[string]cluster.ClusterInformation{
				"active": {
					Enabled:                true,
					InitialFailoverVersion: 1,
					RPCAddress:             FrontendAddress,
				},
			},
		},
		DCRedirectionPolicy: config.DCRedirectionPolicy{Policy: "noop"},
		Services:            servicesConfig(frontendService, historyService, matchingService, workerService, scheduleArm),
		Archival: config.Archival{
			History:    config.HistoryArchival{State: "disabled", EnableRead: false},
			Visibility: config.VisibilityArchival{State: "disabled", EnableRead: false},
		},
		NamespaceDefaults: config.NamespaceDefaults{
			Archival: config.ArchivalNamespaceDefaults{
				History:    config.HistoryArchivalNamespaceDefaults{State: "disabled"},
				Visibility: config.VisibilityArchivalNamespaceDefaults{State: "disabled"},
			},
		},
	}
}

func servicesConfig(frontend, history, matching, worker config.Service, scheduleArm bool) map[string]config.Service {
	m := map[string]config.Service{
		string(primitives.FrontendService): frontend,
		string(primitives.HistoryService):  history,
		string(primitives.MatchingService): matching,
	}
	if scheduleArm {
		// The multi layout runs the internal worker service for every world, so
		// its config must exist even when no schedule is armed.
		m[string(primitives.WorkerService)] = worker
	}
	return m
}

// servicesFor is the list of services the server RUNS, matched to servicesConfig above.
func servicesFor(cfg Config) []string {
	svcs := []string{
		string(primitives.FrontendService),
		string(primitives.HistoryService),
		string(primitives.MatchingService),
	}
	if cfg.ScheduleEveryMs > 0 {
		svcs = append(svcs, string(primitives.WorkerService))
	}
	return svcs
}

// hostOf extracts the literal host from a fixed service address.
func hostOf(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		panic(fmt.Sprintf("temporal: %q is not host:port: %v", addr, err))
	}
	return host
}

// portOf extracts the numeric port from a fixed service address. It panics on a
// malformed constant: that is a programming error in this package, not an input.
func portOf(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		panic(fmt.Sprintf("temporal: %q is not host:port: %v", addr, err))
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		panic(fmt.Sprintf("temporal: %q has a non-numeric port: %v", addr, err))
	}
	return n
}

// waitFrontend polls the frontend's health endpoint until it answers, or the deadline expires.
func waitFrontend(ctx context.Context, c sdkclient.Client) error {
	var lastErr error
	for {
		if _, err := c.CheckHealth(ctx, &sdkclient.CheckHealthRequest{}); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if ctx.Err() != nil {
			return fmt.Errorf("frontend never answered: %w", lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Offer starts one workflow of the world's behaviour. It is the bench's only verb.
func (s *System) Offer(ctx context.Context, i int, wf any, args []any) (sdkclient.WorkflowRun, error) {
	return s.offerAs(ctx, fmt.Sprintf("tn-%05d", i), wf, args)
}

// offerAs is Offer under a caller-chosen workflow ID, which is what a RETRY needs: re-using the failed
// run's ID would be a start the server refuses as already-started, not a retry.
func (s *System) offerAs(ctx context.Context, id string, wf any, args []any) (sdkclient.WorkflowRun, error) {
	opts := sdkclient.StartWorkflowOptions{
		ID:        id,
		TaskQueue: taskQueue,
	}
	if s.cfg.CallerTimeoutMs > 0 {
		opts.WorkflowExecutionErrorWhenAlreadyStarted = true
	}
	if s.cfg.WorkflowRetry != nil {
		// Arm R1: the SERVER retries the failed run, so the re-entry is a new run of the same workflow ID rather
		// than a new ID the caller chose. MaximumAttempts 0 is Temporal's "unlimited".
		opts.RetryPolicy = &sdktemporal.RetryPolicy{
			InitialInterval:    time.Duration(s.cfg.WorkflowRetry.InitialIntervalMs) * time.Millisecond,
			BackoffCoefficient: s.cfg.WorkflowRetry.Backoff,
			MaximumInterval:    time.Duration(s.cfg.WorkflowRetry.MaximumIntervalMs) * time.Millisecond,
			MaximumAttempts:    s.cfg.WorkflowRetry.MaximumAttempts,
		}
	}
	run, err := s.client.ExecuteWorkflow(ctx, opts, wf, args...)
	if err != nil {
		return nil, fmt.Errorf("temporal: start %s: %w", id, err)
	}
	return run, nil
}

// scheduleID is the arm-R4 schedule's id. Fixed, because it must be describable and deletable after the run, and
// one schedule per run keeps the world's identity a function of the config.
const scheduleID = "godes-r4-schedule"

// startSchedule creates the R4 schedule. A failure is RECORDED, never fatal: an arm that could not be armed must
// show up as such in its record rather than look like a world that simply had no second source.
func (s *System) startSchedule(ctx context.Context) {
	sc := s.client.ScheduleClient()
	handle, err := sc.Create(ctx, sdkclient.ScheduleOptions{
		ID: scheduleID,
		Spec: sdkclient.ScheduleSpec{
			Intervals: []sdkclient.ScheduleIntervalSpec{{Every: time.Duration(s.cfg.ScheduleEveryMs) * time.Millisecond}},
		},
		Action: &sdkclient.ScheduleWorkflowAction{
			ID:        "charge",
			Workflow:  s.behaviour.Workflow,
			Args:      s.behaviour.Args(s.cfg, RunInfo{Seed: s.seed, Token: s.token}, 0),
			TaskQueue: taskQueue,
		},
		// Skip, not buffer: an overlap policy of Buffer would queue every missed fire and turn the arm into a
		// backlog test rather than a second-source test.
		Overlap:       enumspb.SCHEDULE_OVERLAP_POLICY_SKIP,
		CatchupWindow: time.Duration(s.cfg.ScheduleCatchupMs) * time.Millisecond,
	})
	if err != nil {
		s.schedErr = shortText(err.Error())
		return
	}
	s.schedHandle = handle
}

// scheduleEvidence describes the schedule -- its own action counters are the arm's ground truth (fires, missed
// catch-up, skipped overlaps) -- and deletes it so the next cell starts clean.
func (s *System) scheduleEvidence(ctx context.Context) {
	if s.cfg.ScheduleEveryMs <= 0 {
		return
	}
	ev := map[string]any{"every_ms": s.cfg.ScheduleEveryMs, "catchup_ms": s.cfg.ScheduleCatchupMs}
	if s.schedErr != "" {
		ev["error"] = s.schedErr
		s.schedule = ev
		return
	}
	if s.schedHandle != nil {
		if d, err := s.schedHandle.Describe(ctx); err == nil && d != nil {
			ev["num_actions"] = d.Info.NumActions
			ev["missed_catchup_window"] = d.Info.NumActionsMissedCatchupWindow
			ev["skipped_overlap"] = d.Info.NumActionsSkippedOverlap
			ev["running_workflows"] = len(d.Info.RunningWorkflows)
			ev["recent_actions"] = len(d.Info.RecentActions)
		} else if err != nil {
			ev["describe_error"] = shortText(err.Error())
		}
		if err := s.schedHandle.Delete(ctx); err != nil {
			ev["delete_error"] = shortText(err.Error())
		}
	}
	// The ledger is the arm's other half: an action whose activity never ran is work the schedule fired and the
	// deadline destroyed, and the ledger is the only place that shows it.
	charges, _ := ledger.snapshot()
	fromSchedule := 0
	for id := range charges {
		if strings.Contains(id, scheduleID) {
			fromSchedule++
		}
	}
	ev["charges_from_schedule"] = fromSchedule
	s.schedule = ev
}

func (s *System) maxRuns() int {
	if s.cfg.MaxRuns > 0 && s.cfg.MaxRuns < maxRuns {
		return s.cfg.MaxRuns
	}
	return maxRuns
}

func (s *System) Drive(t *testing.T) error {
	t.Helper()
	// The evidence sidecars are outputs, not world inputs. Write them after the
	// bubble: a host file operation inside the live world makes the record-root
	// path part of the synctest schedule.
	t.Cleanup(func() {
		s.writeItems(t)
		s.writeBurst(t)
		s.writeProgressLog(t)
	})
	ctx, cancel := context.WithTimeout(context.Background(),
		time.Duration(s.cfg.runWindowMs()+s.cfg.drainWindowMs()+30_000)*time.Millisecond)
	defer cancel()
	s.res = &Result{
		StatusAtEnd:  map[string]int{},
		ClientErrors: map[string]int{},
		OpenTraces:   map[string]OpenTrace{},
	}
	runEpoch = time.Now()

	runsCtx, cancelRuns := context.WithCancel(ctx)
	defer cancelRuns()
	extra := s.cfg.callerGenerations()
	if s.cfg.CallerUncapped {
		extra = 0
	}
	s.done = make(chan runOutcome, 2*maxRuns+extra)

	if len(s.cfg.Restarts) > 0 {
		go s.runRestarts(runsCtx)
	}
	if len(s.cfg.CapacityWindows) > 0 {
		go s.runCapacityWindows(runsCtx)
	}
	if len(s.cfg.PollerWindows) > 0 {
		go s.runPollerWindows(runsCtx)
	}
	if len(s.cfg.DynamicWindows) > 0 {
		go s.runDynamicWindows(runsCtx)
	}
	if s.cfg.ServerRestart != nil {
		go s.runServerRestart(runsCtx)
	}

	stopAt := time.Now().Add(time.Duration(s.cfg.runWindowMs()) * time.Millisecond)
	s.stopAt = stopAt
	midAt := stopAt.Add(-time.Duration(s.cfg.runWindowMs()/2) * time.Millisecond)
	next := time.Now()
	paceUntil := func(at time.Time) {
		for {
			d := time.Until(at)
			if d <= 0 {
				return
			}
			if d > time.Duration(s.cfg.sampleEveryMs())*time.Millisecond {
				d = time.Duration(s.cfg.sampleEveryMs()) * time.Millisecond
			}
			time.Sleep(d)
			s.sample(time.Since(s.runStart).Milliseconds())
		}
	}
	for i := 0; time.Now().Before(stopAt) && s.runCount() < s.maxRuns(); i++ {
		paceUntil(next)
		if !time.Now().Before(stopAt) {
			break
		}
		if g := s.cfg.Gap; g != nil && !s.gapDone {
			now := time.Since(s.runStart).Milliseconds()
			switch {
			case now >= g.AtMs && now < g.AtMs+g.PauseMs:
				next = s.runStart.Add(time.Duration(g.AtMs+g.PauseMs) * time.Millisecond)
				s.subGap = append(s.subGap, true)
				i--
				continue
			case now >= g.AtMs+g.PauseMs:
				s.gapDone = true
			}
		}
		// The arrival's SCHEDULED instant: the sum of the drawn gaps so far, not the instant it fired.
		// The gap sequence is the seed's contract; the fired instant is that plus the machine's drift.
		s.arrivalAt = append(s.arrivalAt, s.arrivalTarget)
		args := s.behaviour.Args(s.cfg, RunInfo{Seed: s.seed, Token: s.token}, i)
		startCtx, cancelStart := context.WithTimeout(runsCtx, startTimeoutMs*time.Millisecond)
		run, err := s.Offer(startCtx, i, s.behaviour.Workflow, args)
		cancelStart()
		if err != nil {
			s.ambiguous = append(s.ambiguous, fmt.Sprintf("tn-%05d", i))
			s.res.UnsureStarts++
		} else {
			s.addRun(run)
			switch {
			case s.cfg.CallerTimeoutMs > 0:
				// Arm R5: the impatient caller replaces the ordinary collect. It waits even when the
				// world asked not to, because waiting for a timeout IS the arm.
				s.noteCallerStart(run, 1)
				go s.impatientCaller(runsCtx, i, run)
			case !s.cfg.NoWait:
				go s.collect(runsCtx, run)
			}
		}
		s.sample(time.Since(s.runStart).Milliseconds())
		if !s.storeMidRead && !time.Now().Before(midAt) {
			s.storeMid = s.readStore()
			s.storeMidRead = true
		}
		gap := spacingMs(s.arrival, s.cfg.EveryMs, s.cfg.Arrivals)
		s.arrivalGaps = append(s.arrivalGaps, gap)
		s.arrivalTarget += gap
		next = time.Now().Add(time.Duration(gap) * time.Millisecond)
	}

	if s.cfg.ScheduleEveryMs > 0 {
		s.startSchedule(ctx)
	}

	// Offering stops here: everything after this instant is the drain, and the regime
	// judgement must not read the instrument stopping the world as a recovery.
	s.stopIndex = len(s.samples)
	s.storeAtStop = s.readStore()

	if s.cfg.RetryGenerations > 0 {
		if s.outcomes == nil {
			s.outcomes = make(map[string]runOutcome, s.runCount())
		}
		s.foldDone()
		s.retryFailed(ctx, runsCtx)
	}

	drainUntil := time.Now().Add(time.Duration(s.cfg.drainWindowMs()) * time.Millisecond)
	for time.Now().Before(drainUntil) && s.inFlight() > 0 {
		time.Sleep(time.Duration(s.cfg.sampleEveryMs()) * time.Millisecond)
		s.foldDone()
		s.sample(time.Since(s.runStart).Milliseconds())
	}

	s.drainExhausted = s.inFlight() > 0

	// Release whatever the drain could not finish. The cancellation is what turns
	// "still running" from a guess into a counted outcome.
	cancelRuns()
	time.Sleep(200 * time.Millisecond)
	s.tally()
	s.reconcile(ctx)
	s.res.Started = s.runCount()
	s.res.Samples = len(s.Samples())
	s.scheduleEvidence(ctx)
	s.runEndMs = time.Since(s.runStart).Milliseconds()
	return nil
}

// Item is one line of the per-start ledger sidecar: what happened to ONE offered start, by arrival order.
type Item struct {
	ID      string `json:"id"`
	Index   int    `json:"index"`
	Start   string `json:"start"`   // answered | unsure (the start RPC got no answer)
	Applied int    `json:"applied"` // charges in the ledger: 0 means the business effect never happened
	Status  string `json:"status,omitempty"`
	Class   string `json:"class,omitempty"` // the outcome's evidence class; empty means it completed
	Closed  int64  `json:"closed_at_ms,omitempty"`
}

// BurstTask is one line of the burst sidecar: one activity task's life, in the bench's clock, with the cohort it belongs to.
type BurstTask struct {
	Execution   string `json:"execution"`
	Generation  int    `json:"generation"`
	ArrivedMs   int64  `json:"arrived_at_ms"`
	ScheduledMs int64  `json:"scheduled_at_ms"`
	StartedMs   int64  `json:"started_at_ms,omitempty"`
	TimedOutMs  int64  `json:"timed_out_at_ms,omitempty"`
	Deferred    bool   `json:"deferred"`
}

// writeBurst leaves the per-task burst ledger beside the row. Sorted by (scheduled_at, execution) so two runs of
// the same world diff line-by-line, and a no-op when the run was not recorded.
func (s *System) writeBurst(t *testing.T) {
	t.Helper()
	if s.runDir == "" || len(s.history.ActivityTasks) == 0 {
		return
	}
	tasks := append([]ActivityTaskTiming(nil), s.history.ActivityTasks...)
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].ScheduledMs != tasks[j].ScheduledMs {
			return tasks[i].ScheduledMs < tasks[j].ScheduledMs
		}
		return tasks[i].Execution < tasks[j].Execution
	})
	var buf strings.Builder
	for _, task := range tasks {
		line, err := json.Marshal(BurstTask{
			Execution: task.Execution, Generation: task.Generation, ArrivedMs: task.ArrivedMs,
			ScheduledMs: task.ScheduledMs,
			StartedMs:   task.StartedMs, TimedOutMs: task.TimedOutMs, Deferred: task.Deferred,
		})
		if err != nil {
			t.Logf("burst.jsonl: marshal %s: %v", task.Execution, err)
			return
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(s.runDir, "burst.jsonl"), []byte(buf.String()), 0o644); err != nil {
		t.Logf("burst.jsonl: %v", err)
	}
}

// writeItems leaves the per-start ledger beside the row (Env.RunDir), which is the one place a bench may write evidence of its own (record.go's tier rule).
func (s *System) writeItems(t *testing.T) {
	t.Helper()
	if s.runDir == "" {
		return
	}
	charges, _ := ledger.snapshot()
	runs := s.runsSnapshot()
	ids := make([]string, 0, len(runs)+len(s.ambiguous))
	seen := make(map[string]struct{}, len(runs)+len(s.ambiguous))
	answered := make(map[string]struct{}, len(runs))
	for _, run := range runs {
		id := run.GetID()
		answered[id] = struct{}{}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, id := range s.ambiguous {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids) // zero-padded ids: lexical order IS arrival order
	var buf strings.Builder
	for i, id := range ids {
		it := Item{ID: id, Index: i, Start: "unsure", Applied: charges[id]}
		if _, ok := answered[id]; ok {
			it.Start = "answered"
		}
		if o, ok := s.outcomes[id]; ok {
			it.Class, it.Closed = o.class, o.closedAtMs
		}
		if st, ok := s.statusByID[id]; ok {
			it.Status = st.String()
		}
		line, err := json.Marshal(it)
		if err != nil {
			t.Logf("items.jsonl: marshal %s: %v", id, err)
			return
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(s.runDir, "items.jsonl"), []byte(buf.String()), 0o644); err != nil {
		t.Logf("items.jsonl: %v", err)
	}
}

// RetryGeneration is one round of "resubmit everything that failed", counted so a caller's patience can be
// read off the record: how many were offered, how many came back, how many failed again.
type RetryGeneration struct {
	Generation int
	Offered    int
	Succeeded  int
	Failed     int
	Unobserved int
	Rejected   int
}

// retryFailed re-offers every workflow that FAILED, in serial generations, and records each generation.
func (s *System) retryFailed(ctx context.Context, runsCtx context.Context) {
	if s.cfg.RetryPatienceMs > 0 {
		until := time.Now().Add(time.Duration(s.cfg.RetryPatienceMs) * time.Millisecond)
		for time.Now().Before(until) && s.inFlight() > 0 {
			time.Sleep(time.Duration(s.cfg.sampleEveryMs()) * time.Millisecond)
			s.sample(time.Since(s.runStart).Milliseconds())
		}
		s.foldDone()
	}
	// Candidates are workflow-FAILED runs only: an unfinished run was cut by the drain, not failed.
	byID := make([]string, 0, len(s.outcomes))
	for id, o := range s.outcomes {
		if o.class == classWorkflow {
			byID = append(byID, id)
		}
	}
	sort.Strings(byID)
	pending := byID
	for gen := 1; gen <= s.cfg.RetryGenerations && len(pending) > 0; gen++ {
		if s.cfg.RetryBackoffMs > 0 {
			wait := time.Duration(s.cfg.RetryBackoffMs) * time.Millisecond
			for i := 1; i < gen; i++ {
				wait *= 2
			}
			if s.cfg.RetryJitterPct > 0 {
				frac := s.retryJitter.Float64() * float64(s.cfg.RetryJitterPct) / 100
				wait += time.Duration(float64(wait) * frac)
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
		}
		rec := RetryGeneration{Generation: gen, Offered: len(pending)}
		done := make(chan runOutcome, len(pending))
		busy := 0
		for i, id := range pending {
			startCtx, cancel := context.WithTimeout(runsCtx, startTimeoutMs*time.Millisecond)
			run, err := s.offerAs(startCtx, fmt.Sprintf("%s-r%d", id, gen), s.behaviour.Workflow,
				s.behaviour.Args(s.cfg, RunInfo{Seed: s.seed, Token: s.token}, i))
			cancel()
			if err != nil {
				rec.Rejected++
				continue
			}
			busy++
			s.retryRuns = append(s.retryRuns, run)
			go s.collectAs(runsCtx, run, done)
		}
		genCtx, cancelGen := context.WithTimeout(runsCtx, time.Duration(s.cfg.drainWindowMs())*time.Millisecond)
		var next []string
		for i := 0; i < busy; i++ {
			select {
			case o := <-done:
				switch o.class {
				case "":
					rec.Succeeded++
				case classWorkflow:
					rec.Failed++
					next = append(next, o.id)
				default:
					rec.Unobserved++
				}
			case <-genCtx.Done():
				rec.Unobserved += busy - i
				i = busy
			}
			s.sample(time.Since(s.runStart).Milliseconds())
		}
		cancelGen()
		s.res.RetryGenerations = append(s.res.RetryGenerations, rec)
		pending = next
	}
}

// collectAs is collect with an explicit done channel, so a retry generation cannot disturb the drain's own
// accounting (s.done belongs to the drain).
func (s *System) collectAs(ctx context.Context, run sdkclient.WorkflowRun, done chan runOutcome) {
	var measured int64
	err := run.Get(ctx, &measured)
	out := runOutcome{id: run.GetID()}
	switch {
	case err == nil:
		out.measured = measured
	case ctx.Err() != nil:
		out.class = classCancelled
	default:
		out.class = classifyClientErr(err)
	}
	out.closedAtMs = time.Since(s.runStart).Milliseconds()
	done <- out
}

// collect waits for one run to reach a terminal state and reports its outcome.
func (s *System) collect(ctx context.Context, run sdkclient.WorkflowRun) {
	var measured int64
	err := run.Get(ctx, &measured)
	out := runOutcome{id: run.GetID()}
	switch {
	case err == nil:
		out.measured = measured
		s.noteSuccess()
	case ctx.Err() != nil:
		out.class = classCancelled
	default:
		out.class = classifyClientErr(err)
	}
	out.closedAtMs = time.Since(s.runStart).Milliseconds()
	s.done <- out
}

// The two outcome classes that are not a workflow failure.
const (
	// classCancelled is the drain cutting a wait. The run's fate is unknown BECAUSE the
	// instrument stopped looking, which is the bench's doing and not the system's.
	classCancelled = "cancelled"
	// classWorkflow is the workflow itself failing, proven by the SDK's own error type.
	classWorkflow = "workflow"
)

// classifyClientErr says what a completion RPC's error is evidence of.
func classifyClientErr(err error) string {
	var (
		wfErr     *sdktemporal.WorkflowExecutionError
		cancelled *sdktemporal.CanceledError
		timedOut  *sdktemporal.TimeoutError
	)
	if errors.As(err, &wfErr) || errors.As(err, &cancelled) || errors.As(err, &timedOut) {
		return classWorkflow
	}
	code := status.Code(err)
	if code == codes.Unknown {
		return "unobserved:" + shortText(err.Error())
	}
	return "unobserved:" + code.String()
}

// shortText folds an error's text onto one truncation, so a record carries evidence rather than
// a stack-sized message.
func shortText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// inFlight is how many runs have not reported an outcome yet.
func (s *System) inFlight() int {
	s.callerMu.Lock()
	n := len(s.runs) - s.finished + s.callerPending
	s.callerMu.Unlock()
	return n
}

// foldDone moves every outcome already on the channel into s.outcomes.
func (s *System) foldDone() {
	if s.outcomes == nil {
		// The drain folds outcomes now, and a world with no retry generation never initialised the map: a nil
		// map write is a panic, and it took every R0/R1 cell of the first phase-B matrix down with it.
		s.outcomes = make(map[string]runOutcome, s.runCount())
	}
	for {
		select {
		case o := <-s.done:
			s.outcomes[o.id] = o
			s.finished++
			if o.class != classCancelled {
				s.closeMs = append(s.closeMs, o.closedAtMs)
			}
		default:
			return
		}
	}
}

// tally folds every collected outcome into the result. Runs that never reported are
// counted as unfinished rather than assumed either way.
func (s *System) tally() {
	if s.outcomes == nil {
		s.outcomes = make(map[string]runOutcome, s.runCount())
	}
	s.foldDone()
	for _, o := range s.outcomes {
		switch o.class {
		case classCancelled:
			s.res.Unfinished++
		case "":
			s.res.Completed++
			if o.measured > s.res.MaxOpMs {
				s.res.MaxOpMs = o.measured
			}
		case classWorkflow:
			s.res.Failed++
		default:
			// The client could not see this run's fate. It is neither a completion nor a
			// failure, and the server is asked for its own answer in reconcile.
			s.res.Unobserved++
			s.res.ClientErrors[o.class]++
		}
	}
	s.res.Unfinished += s.runCount() - (s.res.Completed + s.res.Failed + s.res.Unobserved + s.res.Unfinished)
	sort.Slice(s.closeMs, func(i, j int) bool { return s.closeMs[i] < s.closeMs[j] })
}

// reconcile asks the SERVER about every started run, after the drain.
func (s *System) reconcile(ctx context.Context) {
	// One snapshot for the whole walk: arm R5's caller goroutines append executions while the drain
	// runs, and iterating the live slice would be a race.
	runs := s.runsSnapshot()
	for _, id := range s.ambiguous {
		resp, err := s.client.DescribeWorkflowExecution(ctx, id, "")
		if err != nil {
			// Not found is a refusal. Any other error is "could not tell", which is not a refusal
			// and not an acceptance: it is counted as unread rather than guessed either way.
			if _, notFound := err.(*serviceerror.NotFound); notFound {
				s.res.Rejected++
			} else {
				s.res.UnreadStarts++
			}
			continue
		}
		s.res.IndeterminateStarts++
		s.res.ServerRead++
		st := resp.GetWorkflowExecutionInfo().GetStatus()
		s.res.StatusAtEnd[st.String()]++
		if s.statusByID == nil {
			s.statusByID = make(map[string]enumspb.WorkflowExecutionStatus, len(runs)+len(s.ambiguous))
		}
		s.statusByID[id] = st
		if st == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
			s.res.OpenAtEnd++
			s.countOpenTask(resp.GetPendingWorkflowTask())
			s.countOpenActivities(resp.GetPendingActivities())
			s.recordOpenHistory(ctx, id)
		}
	}
	for _, run := range runs {
		id := run.GetID()
		o := s.outcomes[id]
		resp, err := s.client.DescribeWorkflowExecution(ctx, id, "")
		if err != nil {
			// No server view is not "agreement": the check recuses, and so does the
			// server-side witness.
			continue
		}
		s.res.ServerRead++
		st := resp.GetWorkflowExecutionInfo().GetStatus()
		s.res.StatusAtEnd[st.String()]++
		if s.statusByID == nil {
			s.statusByID = make(map[string]enumspb.WorkflowExecutionStatus, len(runs))
		}
		s.statusByID[id] = st
		if st == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
			s.res.OpenAtEnd++
			s.countOpenTask(resp.GetPendingWorkflowTask())
			s.countOpenActivities(resp.GetPendingActivities())
			s.recordOpenHistory(ctx, id)
		}
		s.compareFates(o, st)
		hc := s.historyCounts(ctx, id)
		s.history.Merge(hc)
		s.considerSlowest(id, hc, 0, "")
	}
	for _, run := range s.retryRuns {
		s.history.Merge(s.historyCounts(ctx, run.GetID()))
	}
	s.captureSlowestTimeline(ctx)
	s.store = s.readStore()
	// The settle read: a row still there after the settle is one the store is not going to delete
	// on its own, which is the difference between a lagging ack manager and a leak.
	if ms := s.cfg.storeSettleMs(); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		s.storeSettled = s.readStore()
		s.settleUsed = true
	}
}

// compareFates records a disagreement between the two witnesses about one run's fate: both have a reading and the readings differ.
func (s *System) compareFates(o runOutcome, st enumspb.WorkflowExecutionStatus) {
	var clientSucceeded bool
	switch o.class {
	case "":
		clientSucceeded = true
	case classWorkflow:
		clientSucceeded = false
	default:
		return
	}
	if clientSucceeded != (st == enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED) {
		s.res.Mismatch++
	}
}

func (s *System) countOpenTask(pwt *workflowpb.PendingWorkflowTaskInfo) {
	switch {
	case pwt == nil:
		s.res.OpenNoTask++
	case pwt.GetState() == enumspb.PENDING_WORKFLOW_TASK_STATE_STARTED:
		s.res.OpenTaskStarted++
		if started := pwt.GetStartedTime(); started != nil {
			if age := time.Since(started.AsTime()).Milliseconds(); age > s.res.OpenTaskStartedOldestMs {
				s.res.OpenTaskStartedOldestMs = age
			}
		}
	default:
		s.res.OpenTaskScheduled++
	}
}

const EmptyEventID int64 = 0

type HistoryCounts struct {
	// WorkflowTaskTimeouts and ActivityTaskTimeouts count the timeout events the server wrote.
	WorkflowTaskTimeouts     int
	ActivityTaskTimeouts     int
	ActivityScheduled        int
	ActivityFailed           int
	ActivityS2STimeouts      int
	ActivityNeverStarted     int
	WorkflowDurationMsMin    int64
	WorkflowDurationMsMax    int64
	WorkflowDurationMsSum    int64
	WorkflowDurationCount    int
	WFTNeverStarted          int
	WFTDeadlineMsMin         int64
	WFTDeadlineMsMax         int64
	WFTDeadlineMsSum         int64
	WFTDeadlineCount         int
	WFTWaitMsMin             int64
	WFTWaitMsMax             int64
	WFTWaitMsSum             int64
	WFTWaitCount             int
	StartLatencyHist         [21]int
	ActivityStartsParked500  int
	ActivityStartsParked3s   int
	ActivityStartsParked     int
	StartLatencyMsMin        int64
	StartLatencyMsMax        int64
	StartLatencyMsSum        int64
	StartLatencyCount        int
	S2STimeoutsAfterOffering int
	S2SDeadlineMsMin         int64
	S2SDeadlineMsMax         int64
	S2SDeadlineMsSum         int64
	S2SDeadlineCount         int
	// WorkflowTaskStarts and ActivityTaskStarts count task dispatches: a timeout is only
	// meaningful next to how many dispatches it happened to.
	WorkflowTaskStarts       int
	ActivityTaskStarts       int
	MaxWorkflowTaskAttempt   int
	MaxWorkflowTaskTimeoutMs int64
	TimerLatenessMsMax       int64
	TimerLatenessMsSum       int64
	TimerLatenessSamples     int
	// Unread is how many runs could not be read at all. It is reported, never assumed zero.
	Unread             int
	ActivityTasks      []ActivityTaskTiming
	WorkflowAttemptSum int
	WorkflowAttempt    int
	// Closes is every execution close instant (ms from the start of offering), whatever closed it. It is what a
	// goodput-at-the-horizon check needs: a count of completions says nothing about WHEN.
	Closes []int64
}

type ActivityTaskTiming struct {
	Execution   string
	Generation  int   // 0 = original scheduling; g = the g-th re-entry through any retry arm
	ArrivedMs   int64 // WORKFLOW_EXECUTION_STARTED
	ScheduledMs int64
	StartedMs   int64 // 0 = never started
	TimedOutMs  int64 // 0 = not closed by a SCHEDULE_TO_START deadline
	Deferred    bool
}

// Merge folds one run's counts in.
func (h *HistoryCounts) Merge(o HistoryCounts) {
	h.ActivityTasks = append(h.ActivityTasks, o.ActivityTasks...)
	h.Closes = append(h.Closes, o.Closes...)
	h.WorkflowAttemptSum += o.WorkflowAttemptSum
	if o.WorkflowAttempt > h.WorkflowAttempt {
		h.WorkflowAttempt = o.WorkflowAttempt
	}
	h.WorkflowTaskTimeouts += o.WorkflowTaskTimeouts
	h.ActivityTaskTimeouts += o.ActivityTaskTimeouts
	h.ActivityScheduled += o.ActivityScheduled
	h.ActivityFailed += o.ActivityFailed
	h.ActivityS2STimeouts += o.ActivityS2STimeouts
	h.ActivityNeverStarted += o.ActivityNeverStarted
	h.WorkflowDurationMsSum += o.WorkflowDurationMsSum
	h.WorkflowDurationCount += o.WorkflowDurationCount
	if o.WorkflowDurationCount > 0 {
		if h.WorkflowDurationCount == o.WorkflowDurationCount || h.WorkflowDurationMsMin == 0 || o.WorkflowDurationMsMin < h.WorkflowDurationMsMin {
			h.WorkflowDurationMsMin = o.WorkflowDurationMsMin
		}
		if o.WorkflowDurationMsMax > h.WorkflowDurationMsMax {
			h.WorkflowDurationMsMax = o.WorkflowDurationMsMax
		}
	}
	h.WFTNeverStarted += o.WFTNeverStarted
	h.WFTDeadlineMsSum += o.WFTDeadlineMsSum
	h.WFTDeadlineCount += o.WFTDeadlineCount
	if o.WFTDeadlineCount > 0 {
		if h.WFTDeadlineCount == o.WFTDeadlineCount || h.WFTDeadlineMsMin == 0 || o.WFTDeadlineMsMin < h.WFTDeadlineMsMin {
			h.WFTDeadlineMsMin = o.WFTDeadlineMsMin
		}
		if o.WFTDeadlineMsMax > h.WFTDeadlineMsMax {
			h.WFTDeadlineMsMax = o.WFTDeadlineMsMax
		}
	}
	h.WFTWaitMsSum += o.WFTWaitMsSum
	h.WFTWaitCount += o.WFTWaitCount
	if o.WFTWaitCount > 0 {
		if h.WFTWaitCount == o.WFTWaitCount || h.WFTWaitMsMin == 0 || o.WFTWaitMsMin < h.WFTWaitMsMin {
			h.WFTWaitMsMin = o.WFTWaitMsMin
		}
		if o.WFTWaitMsMax > h.WFTWaitMsMax {
			h.WFTWaitMsMax = o.WFTWaitMsMax
		}
	}
	for i, v := range o.StartLatencyHist {
		h.StartLatencyHist[i] += v
	}
	h.ActivityStartsParked += o.ActivityStartsParked
	h.ActivityStartsParked500 += o.ActivityStartsParked500
	h.ActivityStartsParked3s += o.ActivityStartsParked3s
	h.StartLatencyMsSum += o.StartLatencyMsSum
	h.StartLatencyCount += o.StartLatencyCount
	if o.StartLatencyCount > 0 {
		if h.StartLatencyCount == o.StartLatencyCount || h.StartLatencyMsMin == 0 || o.StartLatencyMsMin < h.StartLatencyMsMin {
			h.StartLatencyMsMin = o.StartLatencyMsMin
		}
		if o.StartLatencyMsMax > h.StartLatencyMsMax {
			h.StartLatencyMsMax = o.StartLatencyMsMax
		}
	}
	h.S2STimeoutsAfterOffering += o.S2STimeoutsAfterOffering
	h.S2SDeadlineMsSum += o.S2SDeadlineMsSum
	h.S2SDeadlineCount += o.S2SDeadlineCount
	if o.S2SDeadlineCount > 0 {
		if h.S2SDeadlineCount == o.S2SDeadlineCount || h.S2SDeadlineMsMin == 0 || o.S2SDeadlineMsMin < h.S2SDeadlineMsMin {
			h.S2SDeadlineMsMin = o.S2SDeadlineMsMin
		}
		if o.S2SDeadlineMsMax > h.S2SDeadlineMsMax {
			h.S2SDeadlineMsMax = o.S2SDeadlineMsMax
		}
	}
	h.TimerLatenessMsSum += o.TimerLatenessMsSum
	h.TimerLatenessSamples += o.TimerLatenessSamples
	if o.TimerLatenessMsMax > h.TimerLatenessMsMax {
		h.TimerLatenessMsMax = o.TimerLatenessMsMax
	}
	h.WorkflowTaskStarts += o.WorkflowTaskStarts
	h.ActivityTaskStarts += o.ActivityTaskStarts
	if o.MaxWorkflowTaskAttempt > h.MaxWorkflowTaskAttempt {
		h.MaxWorkflowTaskAttempt = o.MaxWorkflowTaskAttempt
	}
	if o.MaxWorkflowTaskTimeoutMs > h.MaxWorkflowTaskTimeoutMs {
		h.MaxWorkflowTaskTimeoutMs = o.MaxWorkflowTaskTimeoutMs
	}
	h.Unread += o.Unread
}

type slowestExec struct {
	ID             string   `json:"id"`
	DurationMs     int64    `json:"duration_ms"`
	Events         int      `json:"events"`
	WFTimeouts     int      `json:"wft_timeouts"`
	ActTimeouts    int      `json:"activity_timeouts"`
	LastEvent      string   `json:"last_event"`
	Timeline       []string `json:"timeline,omitempty"`
	MaxWFTimeoutMs int64    `json:"max_wft_timeout_ms"`
}

// slowestCap bounds how many executions are kept.
const slowestCap = 5

// considerSlowest keeps the slowest few executions seen so far, by duration.
func (s *System) considerSlowest(id string, h HistoryCounts, events int, last string) {
	if h.WorkflowDurationCount == 0 {
		return
	}
	e := slowestExec{
		ID: id, DurationMs: h.WorkflowDurationMsMax, Events: events,
		WFTimeouts: h.WorkflowTaskTimeouts, ActTimeouts: h.ActivityTaskTimeouts,
		LastEvent: last, MaxWFTimeoutMs: h.MaxWorkflowTaskTimeoutMs,
	}
	s.slowMu.Lock()
	defer s.slowMu.Unlock()
	s.slow = append(s.slow, e)
	if len(s.slow) > slowestCap*8 {
		sort.Slice(s.slow, func(i, j int) bool { return s.slow[i].DurationMs > s.slow[j].DurationMs })
		s.slow = s.slow[:slowestCap]
	}
}

// captureSlowestTimeline reads the slowest execution's event list into its row. One RPC, once per run, and
// only when a run has a slowest execution to explain.
func (s *System) captureSlowestTimeline(ctx context.Context) {
	top := s.slowestSorted()
	if len(top) == 0 {
		return
	}
	id := top[0].ID
	iter := s.client.GetWorkflowHistory(ctx, id, "", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	var base time.Time
	var out []string
	for iter.HasNext() && len(out) < 40 {
		ev, err := iter.Next()
		if err != nil {
			out = append(out, "unreadable: "+shortText(err.Error()))
			break
		}
		t := ev.GetEventTime().AsTime()
		if base.IsZero() {
			base = t
		}
		out = append(out, fmt.Sprintf("%s@+%dms", strings.TrimPrefix(ev.GetEventType().String(), "EVENT_TYPE_"),
			t.Sub(base).Milliseconds()))
	}
	s.slowMu.Lock()
	defer s.slowMu.Unlock()
	for i := range s.slow {
		if s.slow[i].ID == id {
			s.slow[i].Timeline = out
			return
		}
	}
}

// slowestSorted is the kept executions, slowest first.
func (s *System) slowestSorted() []slowestExec {
	s.slowMu.Lock()
	out := append([]slowestExec(nil), s.slow...)
	s.slowMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].DurationMs > out[j].DurationMs })
	if len(out) > slowestCap {
		out = out[:slowestCap]
	}
	return out
}

const childDepth = 2

func (s *System) arrivedDuringDegradation(t time.Time) bool {
	if t.IsZero() {
		return false
	}
	for _, r := range s.cfg.Restarts {
		start := s.runStart.Add(time.Duration(r.AtMs) * time.Millisecond)
		end := start.Add(time.Duration(r.PauseMs) * time.Millisecond)
		if !t.Before(start) && t.Before(end) {
			return true
		}
	}
	for _, w := range s.cfg.CapacityWindows {
		start := s.runStart.Add(time.Duration(w.AtMs) * time.Millisecond)
		end := start.Add(time.Duration(w.DurMs) * time.Millisecond)
		if !t.Before(start) && t.Before(end) {
			return true
		}
	}
	return false
}

// degradationWindowMs is the first degradation window in milliseconds from the start of offering: an outage, or else a capacity window.
func (s *System) degradationWindowMs() (start, end int64, ok bool) {
	for _, r := range s.cfg.Restarts {
		return r.AtMs, r.AtMs + r.PauseMs, true
	}
	for _, w := range s.cfg.CapacityWindows {
		return w.AtMs, w.AtMs + w.DurMs, true
	}
	return 0, 0, false
}

func (s *System) historyCounts(ctx context.Context, id string) HistoryCounts {
	return s.historyCountsAt(ctx, id, childDepth)
}

func (s *System) historyCountsAt(ctx context.Context, id string, depth int) HistoryCounts {
	var h HistoryCounts
	iter := s.client.GetWorkflowHistory(ctx, id, "", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	dump := runner.Getenv("TEMPORAL_DUMP_HISTORY") != "" && !s.historyDumped
	if dump {
		s.historyDumped = true
	}
	dueAt := map[int64]time.Time{}
	activityAt := map[int64]time.Time{}
	schedCount := 0
	wftAt := map[int64]time.Time{}
	wftScheduledAt := map[int64]time.Time{}
	var startedAt, closedAt time.Time
	gen := 0
	type childRef struct{ id, runID string }
	var children []childRef
	for iter.HasNext() {
		ev, err := iter.Next()
		if err != nil {
			h.Unread++
			return h
		}
		if dump {
			fmt.Printf("HIST %s id=%d t=%d type=%s\n", id, ev.GetEventId(),
				ev.GetEventTime().AsTime().Sub(s.runStart).Milliseconds(), ev.GetEventType())
		}
		switch ev.GetEventType() {
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED:
			startedAt = ev.GetEventTime().AsTime()
			if a := ev.GetWorkflowExecutionStartedEventAttributes(); a != nil {
				h.WorkflowAttempt = int(a.GetAttempt())
				h.WorkflowAttemptSum += int(a.GetAttempt())
				if att := int(a.GetAttempt()); att > 1 {
					gen = att - 1
				}
			}
			if k := strings.LastIndex(id, "-r"); k >= 0 {
				if g, err := strconv.Atoi(id[k+2:]); err == nil && g > gen {
					gen = g
				}
			}
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_COMPLETED:
			closedAt = ev.GetEventTime().AsTime()
			h.Closes = append(h.Closes, closedAt.Sub(s.runStart).Milliseconds())
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_FAILED,
			enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_CANCELED,
			enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_TERMINATED,
			enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_TIMED_OUT,
			enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_CONTINUED_AS_NEW:
			h.Closes = append(h.Closes, ev.GetEventTime().AsTime().Sub(s.runStart).Milliseconds())
		case enumspb.EVENT_TYPE_TIMER_STARTED:
			if a := ev.GetTimerStartedEventAttributes(); a != nil {
				dueAt[ev.GetEventId()] = ev.GetEventTime().AsTime().Add(a.GetStartToFireTimeout().AsDuration())
			}
		case enumspb.EVENT_TYPE_TIMER_FIRED:
			a := ev.GetTimerFiredEventAttributes()
			if due, ok := dueAt[a.GetStartedEventId()]; ok {
				late := ev.GetEventTime().AsTime().Sub(due).Milliseconds()
				if late < 0 {
					late = 0
				}
				h.TimerLatenessMsSum += late
				h.TimerLatenessSamples++
				if late > h.TimerLatenessMsMax {
					h.TimerLatenessMsMax = late
				}
			}
		case enumspb.EVENT_TYPE_WORKFLOW_TASK_TIMED_OUT:
			h.WorkflowTaskTimeouts++
			if a := ev.GetWorkflowTaskTimedOutEventAttributes(); a != nil {
				if _, ok := wftAt[a.GetStartedEventId()]; !ok {
					h.WFTNeverStarted++
				}
				if started, ok := wftAt[a.GetStartedEventId()]; ok {
					enforced := ev.GetEventTime().AsTime().Sub(started).Milliseconds()
					h.WFTDeadlineMsSum += enforced
					h.WFTDeadlineCount++
					if h.WFTDeadlineMsMin == 0 || enforced < h.WFTDeadlineMsMin {
						h.WFTDeadlineMsMin = enforced
					}
					if enforced > h.WFTDeadlineMsMax {
						h.WFTDeadlineMsMax = enforced
					}
				}
			}
		case enumspb.EVENT_TYPE_WORKFLOW_TASK_STARTED:
			h.WorkflowTaskStarts++
			wftAt[ev.GetEventId()] = ev.GetEventTime().AsTime()
			if a := ev.GetWorkflowTaskStartedEventAttributes(); a != nil {
				if sched, ok := wftScheduledAt[a.GetScheduledEventId()]; ok {
					wait := ev.GetEventTime().AsTime().Sub(sched).Milliseconds()
					if wait < 0 {
						wait = 0
					}
					h.WFTWaitMsSum += wait
					h.WFTWaitCount++
					if h.WFTWaitMsMin == 0 || wait < h.WFTWaitMsMin {
						h.WFTWaitMsMin = wait
					}
					if wait > h.WFTWaitMsMax {
						h.WFTWaitMsMax = wait
					}
				}
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_TIMED_OUT:
			h.ActivityTaskTimeouts++
			at := ev.GetActivityTaskTimedOutEventAttributes()
			if at.GetStartedEventId() == EmptyEventID {
				h.ActivityNeverStarted++
			}
			if tt := at.GetFailure().GetTimeoutFailureInfo().GetTimeoutType(); tt == enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START {
				h.ActivityS2STimeouts++
				// Deaths that land after the load stopped: the drain "succeeding" by deletion rather than by
				// service. Compared against s.stopAt, the same clock the server stamps events with here.
				if !s.stopAt.IsZero() && ev.GetEventTime().AsTime().After(s.stopAt) {
					h.S2STimeoutsAfterOffering++
				}
				if scheduled, ok := activityAt[at.GetScheduledEventId()]; ok {
					enforced := ev.GetEventTime().AsTime().Sub(scheduled).Milliseconds()
					h.S2SDeadlineMsSum += enforced
					h.S2SDeadlineCount++
					if h.S2SDeadlineMsMin == 0 || enforced < h.S2SDeadlineMsMin {
						h.S2SDeadlineMsMin = enforced
					}
					if enforced > h.S2SDeadlineMsMax {
						h.S2SDeadlineMsMax = enforced
					}
					h.ActivityTasks = append(h.ActivityTasks, ActivityTaskTiming{
						Execution:   id,
						Generation:  gen,
						ArrivedMs:   startedAt.Sub(s.runStart).Milliseconds(),
						ScheduledMs: scheduled.Sub(s.runStart).Milliseconds(),
						TimedOutMs:  ev.GetEventTime().AsTime().Sub(s.runStart).Milliseconds(),
						Deferred:    s.arrivedDuringDegradation(startedAt),
					})
				}
			}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_STARTED:
			if a := ev.GetChildWorkflowExecutionStartedEventAttributes(); a != nil {
				if ex := a.GetWorkflowExecution(); ex != nil && ex.GetWorkflowId() != "" {
					children = append(children, childRef{id: ex.GetWorkflowId(), runID: ex.GetRunId()})
				}
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_FAILED:
			h.ActivityFailed++
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED:
			h.ActivityScheduled++
			activityAt[ev.GetEventId()] = ev.GetEventTime().AsTime()
			schedCount++
			if ord := schedCount - 1; ord > gen {
				gen = ord // a re-schedule inside the run is a re-entry for arm R2
			}
		case enumspb.EVENT_TYPE_WORKFLOW_TASK_SCHEDULED:
			wftScheduledAt[ev.GetEventId()] = ev.GetEventTime().AsTime()
			attrs := ev.GetWorkflowTaskScheduledEventAttributes()
			if a := int(attrs.GetAttempt()); a > h.MaxWorkflowTaskAttempt {
				h.MaxWorkflowTaskAttempt = a
			}
			if ms := attrs.GetStartToCloseTimeout().AsDuration().Milliseconds(); ms > h.MaxWorkflowTaskTimeoutMs {
				h.MaxWorkflowTaskTimeoutMs = ms
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_STARTED:
			h.ActivityTaskStarts++
			if a := ev.GetActivityTaskStartedEventAttributes(); a != nil {
				if scheduled, ok := activityAt[a.GetScheduledEventId()]; ok {
					wait := ev.GetEventTime().AsTime().Sub(scheduled).Milliseconds()
					h.ActivityTasks = append(h.ActivityTasks, ActivityTaskTiming{
						Execution:   id,
						Generation:  gen,
						ArrivedMs:   startedAt.Sub(s.runStart).Milliseconds(),
						ScheduledMs: scheduled.Sub(s.runStart).Milliseconds(),
						StartedMs:   ev.GetEventTime().AsTime().Sub(s.runStart).Milliseconds(),
						Deferred:    s.arrivedDuringDegradation(startedAt),
					})
					if wait < 0 {
						wait = 0
					}
					h.StartLatencyMsSum += wait
					h.StartLatencyCount++
					b := int(wait / 100)
					if b > 20 {
						b = 20
					}
					h.StartLatencyHist[b]++
					if wait > 5000 {
						h.ActivityStartsParked++
					}
					if wait > 500 {
						h.ActivityStartsParked500++
					}
					if wait > 3000 {
						h.ActivityStartsParked3s++
					}
					if h.StartLatencyMsMin == 0 || wait < h.StartLatencyMsMin {
						h.StartLatencyMsMin = wait
					}
					if wait > h.StartLatencyMsMax {
						h.StartLatencyMsMax = wait
					}
				}
			}
		}
	}
	if !startedAt.IsZero() && !closedAt.IsZero() {
		d := closedAt.Sub(startedAt).Milliseconds()
		if d < 0 {
			d = 0
		}
		h.WorkflowDurationMsSum += d
		h.WorkflowDurationCount++
		if h.WorkflowDurationMsMin == 0 || d < h.WorkflowDurationMsMin {
			h.WorkflowDurationMsMin = d
		}
		if d > h.WorkflowDurationMsMax {
			h.WorkflowDurationMsMax = d
		}
	}
	if depth > 0 {
		for _, ch := range children {
			iter := s.client.GetWorkflowHistory(ctx, ch.id, ch.runID, false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
			var childH HistoryCounts
			if !iter.HasNext() {
				childH.Unread = 1
			} else if _, err := iter.Next(); err != nil {
				childH.Unread = 1
			}
			h.Merge(childH)
			h.Merge(s.historyCountsAt(ctx, ch.id, depth-1))
		}
	}
	return h
}

type OpenTrace struct {
	// LastEvent is the last event's type, which is the server's own statement of where the
	// execution stopped.
	LastEvent     string
	LastTaskQueue string
	LastAttempt   int
	LastTimeoutMs int64
	EventCount    int
}

func (s *System) recordOpenHistory(ctx context.Context, id string) {
	iter := s.client.GetWorkflowHistory(ctx, id, "", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	tr := OpenTrace{}
	for iter.HasNext() {
		ev, err := iter.Next()
		if err != nil {
			tr.LastEvent = "unreadable: " + shortText(err.Error())
			s.res.OpenTraces[id] = tr
			return
		}
		tr.EventCount++
		tr.LastEvent = ev.GetEventType().String()
		if ev.GetEventType() == enumspb.EVENT_TYPE_WORKFLOW_TASK_SCHEDULED {
			attrs := ev.GetWorkflowTaskScheduledEventAttributes()
			tr.LastTaskQueue = attrs.GetTaskQueue().GetName()
			tr.LastAttempt = int(attrs.GetAttempt())
			tr.LastTimeoutMs = attrs.GetStartToCloseTimeout().AsDuration().Milliseconds()
		}
	}
	s.res.OpenTraces[id] = tr
}

// countOpenActivities records the pending activities of an OPEN execution.
func (s *System) countOpenActivities(acts []*workflowpb.PendingActivityInfo) {
	for _, a := range acts {
		switch a.GetState() {
		case enumspb.PENDING_ACTIVITY_STATE_STARTED:
			s.res.OpenActivityStarted++
			if started := a.GetLastStartedTime(); started != nil {
				if age := time.Since(started.AsTime()).Milliseconds(); age > s.res.OpenActivityOldestMs {
					s.res.OpenActivityOldestMs = age
				}
			}
		default:
			s.res.OpenActivityScheduled++
		}
	}
}

// drainTail is the samples taken after offering stopped: the world emptying.
func (s *System) drainSeries(maxPoints int) []map[string]any {
	tail := s.drainTail()
	if len(tail) == 0 {
		return nil
	}
	step := 1
	if maxPoints > 0 && len(tail) > maxPoints {
		step = (len(tail) + maxPoints - 1) / maxPoints
	}
	out := make([]map[string]any, 0, len(tail)/step+1)
	for i := 0; i < len(tail); i += step {
		smp := tail[i]
		row := map[string]any{"at_ms": smp.AtMs}
		for k, v := range smp.Recorded {
			row[k] = v
		}
		out = append(out, row)
	}
	return out
}

func (s *System) drainTail() []runner.Sample {
	if s.stopIndex > len(s.samples) {
		return nil
	}
	return s.samples[s.stopIndex:]
}

// Stop tears the world down in the order this target needs: the worker's pollers, then the client's connections, then the server.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	s.workerMu.Lock()
	w, wc := s.worker, s.wclient
	s.worker, s.wclient = nil, nil
	s.workerMu.Unlock()
	if w != nil {
		w.Stop()
	}
	if wc != nil {
		wc.Close()
	}
	if s.client != nil {
		s.client.Close()
	}
	if s.downstreamLn != nil {
		_ = s.downstreamLn.Close()
		s.downstreamLn = nil
	}
	if s.capture != nil && s.captured != nil {
		s.capture.StopCapture(s.captured)
	}
	s.serverMu.Lock()
	srv := s.server
	s.server = nil
	s.serverMu.Unlock()
	if srv != nil {
		if err := srv.Stop(); err != nil {
			t.Logf("temporal: stop server: %v", err)
		}
	}
	if runner.Getenv("TEMPORAL_DUMP_OPENERS") != "" {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(g, "connectionOpener") {
				t.Logf("OPENER-GOROUTINE\n%s", g)
			}
		}
	}
	// A store on disk is per run and is deleted with the run; leaving it would hand the next
	// run of this seed a store full of finished work.
	if s.cfg.StoreOnDisk && s.dsn.name != "" {
		_ = os.RemoveAll(filepath.Dir(s.dsn.name))
	}
}

// Describe names the world and, once it has run, what it did.
func (s *System) Describe() string {
	out := s.cfg.String()
	if s.res == nil {
		return out
	}
	return fmt.Sprintf("%s started=%d completed=%d failed=%d unfinished=%d rejected=%d max_op_ms=%d",
		out, s.res.Started, s.res.Completed, s.res.Failed, s.res.Unfinished,
		s.res.Rejected, s.res.MaxOpMs)
}
