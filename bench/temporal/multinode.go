package temporal

// Multi-node layout: one Temporal server per service, each started under its
// own simulated node, plus an SDK worker and the downstream service on theirs.
//
// Temporal's own answer to "run the services separately" is one process per
// service, each constructed with temporal.NewServer(ForServices([service]))
// and the shared static host map. This file is that shape in one process: the
// servers share the process (and therefore the in-memory SQLite store) but
// every goroutine they start is labelled the service's node, so node-targeted
// faults, per-node clocks and the timeline's per-node wait lanes see the
// services separately.

import (
	"errors"
	"fmt"
	"sync"

	"go.temporal.io/server/common/config"
	serverlog "go.temporal.io/server/common/log"
	"go.temporal.io/server/common/membership/static"
	"go.temporal.io/server/common/metrics"
	metricstest "go.temporal.io/server/common/metrics/metricstest"
	"go.temporal.io/server/common/primitives"
	servertemporal "go.temporal.io/server/temporal"

	"github.com/lawRathod/GoDES/runner"
)

// The nodes the multi layout declares. The single layout keeps its historical
// two (serverNode, workerNode); these are new names, so a single-node record
// cannot move by their introduction.
const (
	nodeFrontend     = "temporal-frontend"
	nodeHistory      = "temporal-history"
	nodeMatching     = "temporal-matching"
	nodeInternalWork = "temporal-internal-worker"
	nodeDownstream   = "temporal-downstream"
)

// multiNodeNames is every node a multi-layout fault may target. Multi cells
// run all four Temporal services, so every name here is a started node in the
// cells that declare a fault; the runner refuses a target it cannot resolve.
func multiNodeNames() []string {
	return []string{
		nodeFrontend, nodeHistory, nodeMatching, nodeInternalWork,
		workerNode, nodeDownstream,
	}
}

// startOrder is Temporal's own dependency order (ServerImpl.startServices):
// matching first, then history, then frontend, then the worker service.
var startOrder = []string{
	string(primitives.MatchingService),
	string(primitives.HistoryService),
	string(primitives.FrontendService),
	string(primitives.WorkerService),
}

// serviceNode is the simulated node a service's server runs on.
func serviceNode(service string) string {
	switch service {
	case string(primitives.FrontendService):
		return nodeFrontend
	case string(primitives.HistoryService):
		return nodeHistory
	case string(primitives.MatchingService):
		return nodeMatching
	case string(primitives.WorkerService):
		return nodeInternalWork
	}
	return ""
}

// serviceServer is one service's server and the node its goroutines belong to.
type serviceServer struct {
	service string
	node    string
	srv     servertemporal.Server
}

// serverGroup is one server per service. It implements temporal.Server, so the
// bench's existing Build, Stop and restart paths treat the group exactly like
// the single server they replaced.
type serverGroup struct {
	base    *config.Config
	cfg     Config
	capture *metricstest.CaptureHandler
	dc      *switchableDC

	mu      sync.Mutex
	servers map[string]*serviceServer
	// enabled is the services this world runs, in start order.
	enabled []string
}

// newServerGroup constructs one server per service WITHOUT starting them.
func newServerGroup(base *config.Config, cfg Config, capture *metricstest.CaptureHandler, switchDC *switchableDC) (*serverGroup, error) {
	g := &serverGroup{
		base:    base,
		cfg:     cfg,
		capture: capture,
		dc:      switchDC,
		servers: map[string]*serviceServer{},
	}
	applyDynamicConfig(switchDC, cfg)
	// Multi runs all four Temporal services, including the internal worker
	// service: the target layout gives each of them a node, and a service that
	// is absent from the topology cannot be faulted or observed there.
	for _, svc := range startOrder {
		s, err := g.build(svc)
		if err != nil {
			return nil, err
		}
		g.servers[svc] = s
		g.enabled = append(g.enabled, svc)
	}
	return g, nil
}

// build constructs one service's server. Each server gets its own membership
// instance over the same static host map, which is what lets separate servers
// resolve each other the way separate processes do.
func (g *serverGroup) build(service string) (*serviceServer, error) {
	node := serviceNode(service)
	if node == "" {
		return nil, fmt.Errorf("temporal: multi layout: no node for service %q", service)
	}
	hosts := map[primitives.ServiceName]static.Hosts{
		primitives.FrontendService: static.SingleLocalHost(FrontendAddress),
		primitives.HistoryService:  static.SingleLocalHost(HistoryAddress),
		primitives.MatchingService: static.SingleLocalHost(MatchingAddress),
		primitives.WorkerService:   static.SingleLocalHost(WorkerAddress),
	}
	dc := g.dc.m
	var srv servertemporal.Server
	var err error
	runner.WithNode(node, func() {
		srv, err = servertemporal.NewServer(
			servertemporal.WithConfig(g.base),
			servertemporal.ForServices([]string{service}),
			servertemporal.WithStaticHosts(hosts),
			servertemporal.WithDynamicConfigClient(dc),
			servertemporal.WithCustomMetricsHandler(metrics.Handler(g.capture)),
			servertemporal.WithLogger(serverlog.NewNoopLogger()),
		)
	})
	if err != nil {
		return nil, fmt.Errorf("temporal: construct %s server: %w", service, err)
	}
	return &serviceServer{service: service, node: node, srv: srv}, nil
}

// Start starts every server in dependency order, each under its service's node.
// Temporal's Start returns once its services are up, so the servers are started
// one after another: a later service's first call then finds the earlier ones
// listening instead of retrying into an empty ring.
func (g *serverGroup) Start() error {
	for _, svc := range g.enabled {
		g.mu.Lock()
		s := g.servers[svc]
		g.mu.Unlock()
		if s == nil {
			return fmt.Errorf("temporal: multi layout: %s was never built", svc)
		}
		if err := startService(s); err != nil {
			return err
		}
	}
	return nil
}

// startService starts one already-built server under its node.
func startService(s *serviceServer) error {
	var err error
	runner.WithNode(s.node, func() { err = s.srv.Start() })
	if err != nil {
		return fmt.Errorf("temporal: start %s on %s: %w", s.service, s.node, err)
	}
	return nil
}

// Stop stops every server in reverse dependency order, each under its node, so
// the shutdown goroutines are attributed to the service they belong to.
func (g *serverGroup) Stop() error {
	var errs []error
	for i := len(g.enabled) - 1; i >= 0; i-- {
		svc := g.enabled[i]
		g.mu.Lock()
		s := g.servers[svc]
		g.mu.Unlock()
		if s == nil {
			continue
		}
		if err := stopService(s); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func stopService(s *serviceServer) error {
	var err error
	runner.WithNode(s.node, func() { err = s.srv.Stop() })
	if err != nil {
		return fmt.Errorf("temporal: stop %s on %s: %w", s.service, s.node, err)
	}
	return nil
}

// stopServiceByName stops one running service, leaving the rest up. It is the
// stop half of a node crash: the transport cut and the disk boundary are the
// runner's, this abandons the service's process state.
func (g *serverGroup) stopServiceByName(service string) error {
	g.mu.Lock()
	s := g.servers[service]
	g.mu.Unlock()
	if s == nil {
		return fmt.Errorf("temporal: multi layout: %s is not running", service)
	}
	return stopService(s)
}

// restartService builds a fresh server for one service and starts it under the
// service's node, over the same store and addresses. A stopped temporal.Server
// cannot be restarted, so the crash path builds a new one.
func (g *serverGroup) restartService(service string) error {
	s, err := g.build(service)
	if err != nil {
		return err
	}
	if err := startService(s); err != nil {
		return err
	}
	g.mu.Lock()
	g.servers[service] = s
	g.mu.Unlock()
	return nil
}

// controls maps each service node to the stop/start pair a scheduled
// crash.process or crash.host needs.
func (s *System) nodeControls() map[string]runner.NodeControl {
	g, ok := s.server.(*serverGroup)
	if !ok {
		return nil
	}
	out := map[string]runner.NodeControl{}
	for _, svc := range g.enabled {
		service := svc
		node := serviceNode(service)
		out[node] = runner.NodeControl{
			Stop:  func() { _ = g.stopServiceByName(service) },
			Start: func() error { return g.restartService(service) },
		}
	}
	return out
}
