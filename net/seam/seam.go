package seam

import (
	"context"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/fake"
)

// ephemeralBase is where the simulated port allocator starts.
const (
	ephemeralBase = 40000
	ephemeralTop  = 60000
)

// Registry maps simulated addresses onto transport endpoints and holds the two closures the runtime net seam calls.
type Registry struct {
	dialer *fake.FakeDialer

	mu        sync.Mutex
	hosts     map[string]struct{}
	loopback  bool // every loopback address is simulated space (DeclareLoopback)
	addrs     map[string]struct{}
	listeners map[string]*fake.FakeListener
	nextPort  int
	bypassed  map[string]struct{} // addresses that reached the kernel, for S0b's report
	real      map[string]struct{} // addresses that must reach the kernel (AllowReal)
	// down maps an address whose node suffered crash.host to that node. While
	// it is present a dial waits for its context instead of being refused, and
	// a later bind of the same address clears it. downWait is closed when the
	// node resumes, so a pending dial retries instead of waiting forever on a
	// context the prober never cancels.
	down     map[string]string
	downWait map[string]chan struct{}

	installed bool

	// fio is the file charge's policy, its account and its per-fd bookkeeping (see filecost.go).
	fio fileCostState
}

// New builds a registry with a constant one-way delay.
func New(latency time.Duration) *Registry {
	return &Registry{
		dialer: fake.NewFakeDialer(latency),
		hosts:  map[string]struct{}{},
		addrs:  map[string]struct{}{},
	}
}

// NewWithPolicy builds a registry with an explicit network policy, which
// is where drops, jitter and partitions come from.
func NewWithPolicy(policy fake.NetworkPolicy) *Registry {
	return &Registry{
		dialer: fake.NewFakeDialerWithPolicy(policy),
		hosts:  map[string]struct{}{},
		addrs:  map[string]struct{}{},
	}
}

func (r *Registry) initMaps() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hosts == nil {
		r.hosts = map[string]struct{}{}
	}
	if r.addrs == nil {
		r.addrs = map[string]struct{}{}
	}
	if r.listeners == nil {
		r.listeners = map[string]*fake.FakeListener{}
	}
	if r.bypassed == nil {
		r.bypassed = map[string]struct{}{}
	}
	if r.real == nil {
		r.real = map[string]struct{}{}
	}
	if r.down == nil {
		r.down = map[string]string{}
	}
	if r.downWait == nil {
		r.downWait = map[string]chan struct{}{}
	}
	if r.nextPort == 0 {
		r.nextPort = ephemeralBase
	}
}

// SetDelivery installs the primitive that realizes a message's delay.
func (r *Registry) SetDelivery(fn func(delay time.Duration, deliver func())) {
	r.dialer.SetBubbleDelivery(fn)
}

// DeclareLoopback marks EVERY loopback address (127.0.0.0/8 and ::1) as simulated space.
func (r *Registry) DeclareLoopback() {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loopback = true
}

// DeclareHost marks every address on the given hosts as simulated.
func (r *Registry) DeclareHost(hosts ...string) {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range hosts {
		r.hosts[h] = struct{}{}
	}
}

// AllowKernelLoopback UNDOES DeclareLoopback for this run: loopback addresses go back to the kernel.
func (r *Registry) AllowKernelLoopback() {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loopback = false
}

// Declare marks exact addresses as simulated without binding anything.
func (r *Registry) Declare(addrs ...string) {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range addrs {
		r.addrs[a] = struct{}{}
	}
}

func (r *Registry) Listen(addr string) (net.Listener, error) {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	_, l, err := r.bindLocked(addr)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// NodeAt returns the simulated node that owns the listener at address, or ""
// when no node is listening there. A listener is owned by the node whose
// goroutine called Listen; that mapping is what lets a link fault resolve the
// destination of a dial to a real host:port.
func (r *Registry) NodeAt(address string) string {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	if l, ok := r.listeners[address]; ok {
		return l.Owner()
	}
	return ""
}

// Install registers the two closures on the runtime net seam.
func (r *Registry) Install() bool {
	if !rtseam.InstallNet(r.dial, r.listen) {
		return false
	}
	r.installed = true
	return true
}

func (r *Registry) Close() error { return r.dialer.Close() }

// Uninstall removes both hooks, returning the process to the kernel path. A stock
// build has nothing to remove.
func (r *Registry) Uninstall() { rtseam.InstallNet(nil, nil) }

// Installed reports whether this registry's closures are live.
func (r *Registry) Installed() bool { return r.installed }

// CrashNode makes node unreachable at the transport: it closes every listener the node
// registered and every connection in which either endpoint belongs to it. Peers see a dead
// transport, not a graceful close, and the node's addresses are released so a restart can bind
// them again. The count is the number of listeners and endpoints closed.
func (r *Registry) CrashNode(node string) int {
	r.initMaps()
	return r.dialer.CloseNode(node)
}

// CrashNodeReset makes node unreachable with ECONNRESET on established
// connections: its listeners close, and both ends of every connection that
// involves it report the reset. It is crash.process's transport effect.
func (r *Registry) CrashNodeReset(node string) int {
	r.initMaps()
	return r.dialer.ResetNode(node)
}

// CrashNodeSilence makes node unreachable as a crashed host: its listeners
// close, established connections go silent (no EOF, no RST), and dials to its
// addresses wait for their context until ResumeNode or a new listener binding.
// It is crash.host's transport effect.
func (r *Registry) CrashNodeSilence(node string) int {
	r.initMaps()
	r.mu.Lock()
	for addr, l := range r.listeners {
		if l.Owner() == node {
			r.down[addr] = node
			if r.downWait[addr] == nil {
				r.downWait[addr] = make(chan struct{})
			}
		}
	}
	r.mu.Unlock()
	return r.dialer.SilenceNode(node)
}

// ResumeNode clears node's host-down addresses and closes the endpoints the
// host crash silenced. A restarted server binds its addresses again; until it
// does, a dial keeps waiting rather than being refused. The old connections
// stay dead, as a rebooted host's do.
func (r *Registry) ResumeNode(node string) {
	r.initMaps()
	r.mu.Lock()
	for addr, owner := range r.down {
		if owner == node {
			if ch := r.downWait[addr]; ch != nil {
				close(ch)
			}
			delete(r.down, addr)
			delete(r.downWait, addr)
		}
	}
	r.mu.Unlock()
	r.dialer.CloseSilenced(node)
}

// dial is the closure the seam calls from (*Dialer).DialContext.
func (r *Registry) dial(ctx context.Context, _, address string) (net.Conn, error, bool) {
	if !r.simulated(address) {
		r.noteBypass("dial", address)
		return nil, nil, false
	}
	r.initMaps()
	var live bool
	for {
		r.mu.Lock()
		_, live = r.listeners[address]
		owner, down := r.down[address]
		ch := r.downWait[address]
		r.mu.Unlock()
		if !down {
			break
		}
		// A crashed host's stack does not answer a SYN: the connect waits for
		// its context. ResumeNode closes ch, so a pending connect retries and
		// reaches the restarted listener instead of leaking.
		select {
		case <-ctx.Done():
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("seam: %s is down (%s): %w", address, owner, err), true
			}
			return nil, fmt.Errorf("seam: %s is down (%s)", address, owner), true
		case <-ch:
		}
	}
	if !live {
		// Refused, like the kernel would refuse it -- and critically NOT the
		// fallback path, which for a simulated host is a real socket attempt.
		// The syscall error is what a target matches on; the message names the
		// simulated endpoint, which the kernel error cannot.
		return nil, fmt.Errorf("seam: no simulated endpoint listening at %s: %w", address, syscall.ECONNREFUSED), true
	}
	c, err := r.dialer.DialContext(ctx, address)
	return c, err, true
}

// listen is the closure the seam calls from (*ListenConfig).Listen.
func (r *Registry) listen(_ context.Context, _, address string) (net.Listener, error, bool) {
	if !r.simulated(address) {
		r.noteBypass("listen", address)
		return nil, nil, false
	}
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	_, l, err := r.bindLocked(address)
	if err != nil {
		return nil, err, true
	}
	return l, nil, true
}

// bindLocked allocates if needed, registers the listener and records it. The
// caller holds r.mu.
func (r *Registry) bindLocked(address string) (string, *fake.FakeListener, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", nil, fmt.Errorf("seam: %q is not host:port: %w", address, err)
	}
	if _, dup := r.listeners[address]; dup {
		return "", nil, fmt.Errorf("seam: %s already has a listener", address)
	}
	if port == "0" {
		p, err := r.allocPortLocked(host)
		if err != nil {
			return "", nil, err
		}
		address = net.JoinHostPort(host, strconv.Itoa(p))
	}
	l := r.dialer.RegisterListener(address)
	l.SetOwner(rtseam.NodeName())
	r.listeners[address] = l
	r.addrs[address] = struct{}{}
	if ch := r.downWait[address]; ch != nil {
		close(ch)
		delete(r.downWait, address)
	}
	delete(r.down, address)
	// The address is released when the listener closes, so a service that restarts can bind its own
	// port again -- the first thing every real server does after a restart.
	l.SetCloseHook(func() {
		r.mu.Lock()
		if r.listeners[address] == l {
			delete(r.listeners, address)
		}
		r.mu.Unlock()
	})
	return address, l, nil
}

// allocPortLocked hands out the next free simulated port on host. The caller
// holds r.mu.
func (r *Registry) allocPortLocked(host string) (int, error) {
	for p := r.nextPort; p < ephemeralTop; p++ {
		a := net.JoinHostPort(host, strconv.Itoa(p))
		if _, taken := r.addrs[a]; taken {
			continue
		}
		r.nextPort = p + 1
		return p, nil
	}
	return 0, fmt.Errorf("seam: simulated port space exhausted (%d..%d)", ephemeralBase, ephemeralTop)
}

// simulated reports whether an address is inside the simulated space.
func (r *Registry) simulated(address string) bool {
	r.initMaps()
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.real[address]; ok {
		return false // explicit opt-out: this endpoint must reach the kernel
	}
	if r.loopback {
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	if _, ok := r.addrs[address]; ok {
		return true
	}
	_, ok := r.hosts[host]
	return ok
}

// noteBypass records an address that reached the kernel because it is outside the declared space, and reports it once when DSTNET_REPORT=1.
func (r *Registry) noteBypass(op, address string) {
	key := op + " " + address
	r.mu.Lock()
	_, seen := r.bypassed[key]
	if !seen {
		r.bypassed[key] = struct{}{}
	}
	r.mu.Unlock()
	if !seen && os.Getenv("DSTNET_REPORT") != "" {
		fmt.Printf("BYPASS %s\n", key)
	}
}

// Bypasses returns the addresses that reached the kernel, sorted, one
// "<op> <addr>" per entry. Empty means every dial and listen was simulated.
func (r *Registry) Bypasses() []string {
	r.initMaps()
	r.mu.Lock()
	out := make([]string, 0, len(r.bypassed))
	for k := range r.bypassed {
		out = append(out, k)
	}
	r.mu.Unlock()
	sort.Strings(out)
	return out
}

// Config is what a bench declares about the network it wants: how long a message takes,
// what happens to it, who watches it, and which endpoints must stay real.
type Config struct {
	// Latency is the base one-way delay, used when Policy is nil.
	Latency time.Duration
	// Policy replaces the constant latency with something richer — jitter, drops,
	// partitions. fake.NewCompositePolicy combines several.
	Policy fake.NetworkPolicy
	// Observer receives one record per write (tracing, metrics). Nil disables it.
	Observer fake.TransportObserver
	// Real lists addresses that must keep reaching the kernel: a docker leg's MySQL, or a
	// peer in another process. An address here is never simulated.
	Real       []string
	Schedule   *faults.Schedule
	Faults     []Fault
	Clock      func() time.Duration
	FileCost   FileCost
	StreamDrop bool
	Deliver    func(delay time.Duration, deliver func())
	// Seed is the run seed for the draws a transport policy makes. It only
	// matters for the legacy Faults list; the fault Schedule draws by hash.
	Seed uint64
}

// bubbleDeliver is the default delivery: the program's own clock.
func bubbleDeliver(delay time.Duration, deliver func()) {
	time.AfterFunc(delay, deliver)
}

func Install(cfg Config) (*Registry, bool) {
	r := Build(cfg)
	if !r.Install() {
		return r, false
	}
	return r, true
}

func Build(cfg Config) *Registry {
	var r *Registry
	if pol := policyFor(cfg); pol != nil {
		if pw, ok := pol.(interface{ PrewarmRNGs() }); ok {
			pw.PrewarmRNGs() // deterministic substream order
		}
		r = NewWithPolicy(pol)
	} else {
		r = New(cfg.Latency)
	}
	if cfg.FileCost != nil {
		// The charge is a POLICY: nothing here has a default cost, so an undeclared bench runs with
		// no charge at all (and its record is byte-identical to one from a tree without the field).
		r.SetFileCost(cfg.FileCost)
	}
	r.DeclareLoopback()
	r.DeclareHost("", "0.0.0.0", "::", "localhost")
	r.AllowReal(cfg.Real...)
	if cfg.Observer != nil {
		r.dialer.SetTransportObserver(cfg.Observer)
	}
	if cfg.StreamDrop {
		r.dialer.SetStreamDrop(true)
	}
	if cfg.Deliver == nil {
		cfg.Deliver = bubbleDeliver
	}
	r.SetDelivery(cfg.Deliver)
	return r
}

func (r *Registry) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	c, err, routed := r.dial(ctx, network, address)
	if !routed {
		return nil, fmt.Errorf("seam: %s is not simulated; declare it or list it in Config.Real", address)
	}
	return c, err
}

// AllowReal removes addresses from the simulated space so they reach the kernel.
func (r *Registry) AllowReal(addrs ...string) {
	r.initMaps()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range addrs {
		r.real[a] = struct{}{}
	}
}

// Fault is one transport fault a bench declares: a kind, and a window over the run's clock.
type Fault struct {
	// Kind is "delay", "jitter", "drop" or "partition".
	Kind string
	// From and Until bound the window in the run's clock (virtual in a bubble).
	// Until == 0 means open-ended from From.
	From, Until time.Duration
	// Delay is the added one-way delay for "delay"; Jitter adds spread for "jitter".
	Delay, Jitter time.Duration
	// DropRate is the drop probability for "drop" (and the base for "jitter"). For
	// "partition" the policy severs hosts whose groups differ.
	DropRate         float64
	FromHost, ToHost string
	GroupFn          func(host string) int
}

// policy builds the policy the dialer will use: the base latency, plus one windowed policy per declared fault.
func (f Fault) policy(seed uint64, clock func() time.Duration) fake.NetworkPolicy {
	var inner fake.NetworkPolicy
	switch f.Kind {
	case "delay":
		if f.FromHost != "" || f.ToHost != "" {
			inner = &linkDelayPolicy{
				from: f.FromHost, to: f.ToHost, delay: f.Delay,
			}
		} else {
			inner = fake.NewSimpleNetworkPolicy(seed, fake.SimpleNetworkConfig{Latency: f.Delay})
		}
	case "jitter":
		inner = fake.NewSimpleNetworkPolicy(seed, fake.SimpleNetworkConfig{
			Latency: f.Delay, LatencyJitter: f.Jitter, DropRate: f.DropRate})
	case "drop":
		inner = fake.NewSimpleNetworkPolicy(seed, fake.SimpleNetworkConfig{DropRate: f.DropRate})
	case "partition":
		inner = fake.NewPartitionPolicy(clock, fake.PartitionConfig{
			Start: f.From, End: f.Until, GroupFn: f.GroupFn})
		return inner // a partition policy owns its own window
	default:
		panic(fmt.Sprintf("seam: unknown fault kind %q", f.Kind))
	}
	return fake.NewWindowPolicy(clock, f.From, f.Until, inner)
}

// linkDelayPolicy adds latency to ONE direction of ONE link and nothing else.
type linkDelayPolicy struct {
	from, to string
	delay    time.Duration
}

func (p *linkDelayPolicy) matches(src, dst string) bool {
	if p.from != "" && !strings.HasSuffix(src, p.from) {
		return false
	}
	if p.to != "" && !strings.HasSuffix(dst, p.to) {
		return false
	}
	return true
}

func (p *linkDelayPolicy) Latency(src, dst string, _ []byte) time.Duration {
	if p.matches(src, dst) {
		return p.delay
	}
	return 0
}

func (p *linkDelayPolicy) ShouldDrop(string, string, []byte) bool { return false }

// policyFor composes the base latency with every declared fault window.
func defaultClock() func() time.Duration {
	installed := time.Now()
	return func() time.Duration {
		return max(time.Since(installed), 0)
	}
}

func policyFor(cfg Config) fake.NetworkPolicy {
	if len(cfg.Faults) == 0 && cfg.Schedule == nil {
		return cfg.Policy
	}
	if len(cfg.Faults) == 0 && cfg.Policy == nil && cfg.Latency <= 0 {
		// A schedule with no nominal link: the schedule policy is the whole world.
		return newSchedulePolicy(cfg)
	}
	clock := cfg.Clock
	if clock == nil {
		clock = defaultClock()
	}
	members := []fake.NetworkPolicy{}
	if cfg.Latency > 0 {
		members = append(members, fake.NewSimpleNetworkPolicy(cfg.Seed,
			fake.SimpleNetworkConfig{Latency: cfg.Latency}))
	}
	if cfg.Policy != nil {
		members = append(members, cfg.Policy)
	}
	for _, f := range cfg.Faults {
		members = append(members, f.policy(cfg.Seed, clock))
	}
	if sp := newSchedulePolicy(cfg); sp != nil {
		members = append(members, sp)
	}
	if len(members) == 0 {
		return cfg.Policy
	}
	return fake.NewCompositePolicy(members...)
}
