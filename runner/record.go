package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/lawRathod/GoDES/net/seam"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// armedOf names what a schedule armed, nil-safely: the quiet arm has no schedule at all, and a row must be
// able to say "nothing was armed" without the renderer dereferencing a nil pointer to find that out.
func armedOf(s *faults.Schedule) []string {
	if s == nil {
		return nil
	}
	return faults.Describe(s.Faults())
}

// Record is one run's row.
type Record struct {
	// Identity. Every row carries the process facts, so a file stays readable after being
	// concatenated across sweeps, machines and commits.
	Bench         string `json:"bench"`
	Seed          int64  `json:"seed"`
	SchemaVersion int    `json:"schema_version,omitempty"`
	Exp           string `json:"exp,omitempty"`
	Arm           string `json:"arm"`
	Profile       string `json:"profile"`
	Outcome       string `json:"outcome"` // ran | setup-failed | run-failed | refused | wedged | budget-aborted
	Phase         string `json:"phase,omitempty"`
	Failure       string `json:"failure,omitempty"`
	Commit        string `json:"commit,omitempty"`
	Toolchain     string `json:"toolchain,omitempty"`
	Tags          string `json:"tags,omitempty"`
	Overlay       string `json:"overlay,omitempty"`
	At            string `json:"at,omitempty"`

	World    any    `json:"world,omitempty"`
	Describe string `json:"describe,omitempty"`
	// Nodes is the run's simulated-node table in index order, exactly as the
	// seam registered it. Index 0 is the unlabelled harness and is implicit;
	// a run that declared no node leaves the field out.
	Nodes []NodeRecord `json:"nodes,omitempty"`
	// Syscalls is the raw-syscall report: every trap inside the bubble that
	// the seam did not virtualise, counted by number. A run with no raw
	// syscalls omits it.
	Syscalls *rtseam.SyscallStats `json:"syscalls,omitempty"`
	// Pointer is present only when the pointer-identity table overflowed:
	// the count of pointer-key hashes that fell back to the address, and the
	// table state that caused it. A non-zero block also adds the failing
	// pointer_identity_overflow check, so the run's claim is void.
	Pointer *rtseam.PointerStats `json:"pointer,omitempty"`
	// VFS is the simulated disk's block: the nodes that mounted one and the path calls that
	// bypassed it. A run that mounted nothing omits it.
	VFS *VFSRecord `json:"vfs,omitempty"`
	// Sched is the scheduler the run actually used. It is absent in a stock
	// build, which has no seam to force or report one.
	Sched *Sched `json:"sched,omitempty"`
	// CPU is the modelled CPU ledger: the rates, and each node's busy time
	// over the run's virtual span. It is absent in a stock build, which has no
	// ledger, and on a row written before the run finished.
	CPU *CPU `json:"cpu,omitempty"`
	// HorizonMs is the VIRTUAL length the bench's plan asked for, when it declares one. It is recorded so a
	// cell can be read as "10 s of virtual time" -- the wall budget is the harness's cost, not the world's.
	HorizonMs int64          `json:"horizon_ms,omitempty"`
	Pinned    []string       `json:"pinned,omitempty"`
	Details   any            `json:"details,omitempty"`
	Deadlines map[string]int `json:"deadlines,omitempty"`
	Regime    *Regime        `json:"regime,omitempty"`
	Series    []Series       `json:"series,omitempty"`
	// Samples is the stated reason a bench has no series ("n/a: ..."), so a reader can tell
	// "no channel" from "an unfed channel". A bench with series leaves it empty.
	Samples string  `json:"samples,omitempty"`
	Phases  []Phase `json:"phases,omitempty"`
	// Clocks is the declared per-node clock: the steps that move only that
	// node's wall reading and the windows in which it drifts. Omitted when no
	// clock fault targets a node, so an untargeted row is unchanged.
	Clocks []ClockRecord `json:"clocks,omitempty"`
	// Wedge is present only when the run stopped making progress: the
	// goroutines stuck on each node and why. A healthy run omits it.
	Wedge *Wedge `json:"wedge,omitempty"`

	Faults Faults `json:"faults"`

	Checks []CheckRecord `json:"checks,omitempty"`

	Envelope           string `json:"envelope,omitempty"`
	Fingerprint        string `json:"fingerprint,omitempty"`
	FingerprintControl string `json:"fingerprint_control,omitempty"`

	WallMs       int64  `json:"wall_ms"`
	WallMsUnread string `json:"wall_ms_unread,omitempty"`

	Network *Network `json:"network,omitempty"`

	RunDir string `json:"-"`
	// RecordRoot is DST_RECORD as read outside the bubble. A row written from
	// inside the bubble needs it because the host variable is not visible there.
	RecordRoot string `json:"-"`
	// buildID is the identity a row written from inside the bubble resolved
	// there. It is nil for a normal row, which stamps itself after the bubble.
	buildID *identity
	// timeline is the run's timeline.ndjson, assembled after the bubble and
	// written beside record.json. It is not a JSON field, so it is outside
	// the fingerprint and a reader never sees it in the row.
	timeline []byte
}

// Sched is the effective scheduler state for one row: the policy the run
// asked for, the P count and async-preemption setting the runtime ended up
// with, and whether the seam had to override the host to get there.
type Sched struct {
	Policy string `json:"policy"`
	// K is pct's level count; absent for every other policy.
	K uint32 `json:"k,omitempty"`
	// Classes is the priority policy's node table (name -> class, "" is the
	// harness), recorded only under that policy.
	Classes      map[string]uint8 `json:"classes,omitempty"`
	Procs        int32            `json:"procs"`
	AsyncPreempt bool             `json:"async_preempt"`
	Forced       bool             `json:"forced"`
}

type Faults struct {
	Declared  uint64       `json:"declared"`
	Reached   uint64       `json:"reached"`
	Fired     uint64       `json:"fired"`
	Decisions uint64       `json:"decisions,omitempty"`
	Transport Plane        `json:"transport"`
	Machine   MachinePlane `json:"machine"`
	// Node is one node crash or pause's engagement. Absent when the run
	// declared no node fault, so an untargeted row is unchanged.
	Node *Plane `json:"node,omitempty"`
	// VFS is the simulated disk's engagement. Absent when the run declared no disk fault, so a
	// record from a run that never armed one is unchanged.
	VFS   *Plane   `json:"vfs,omitempty"`
	Armed []string `json:"armed,omitempty"`
	// Targeted is one row per fault that names a node or a link, because a
	// targeted declaration is what a reader must be able to check one dose at a
	// time. Omitted when nothing is targeted.
	Targeted []TargetRow `json:"targeted,omitempty"`
	// NoPlane names declared faults whose plane was never installed, and Unreached those the owning
	// plane never reached. An armed fault that reached nothing makes its cell INCONCLUSIVE, not clean.
	NoPlane   []string `json:"no_plane,omitempty"`
	Unreached []string `json:"unreached,omitempty"`
	Unread    string   `json:"unread,omitempty"`
}

// TargetRow is one targeted fault's armed/reached/fired account. The plane's
// aggregate counters stay in Plane/MachinePlane; this row says which target
// the dose reached.
type TargetRow struct {
	Site    string `json:"site"`
	Kind    string `json:"kind"`
	Node    string `json:"node,omitempty"`
	Peer    string `json:"peer,omitempty"`
	Armed   bool   `json:"armed"`
	Reached bool   `json:"reached"`
	Fired   uint64 `json:"fired"`
}

// ClockRecord is one node's declared clock, in the units a reader compares:
// milliseconds from the run's origin, and permille for a drift rate.
type ClockRecord struct {
	Node string `json:"node"`
	// OffsetMs is the constant offset the node starts with: every step declared
	// at instant 0, added together.
	OffsetMs int64              `json:"offset_ms,omitempty"`
	Steps    []ClockStepRecord  `json:"steps,omitempty"`
	Drift    []ClockDriftRecord `json:"drift,omitempty"`
	// Monotonic states the rule this run followed, so a reader does not have to
	// infer it from the numbers.
	Monotonic string `json:"monotonic"`
}

// ClockStepRecord is one scheduled forward jump of a node's wall clock.
type ClockStepRecord struct {
	AtMs     int64 `json:"at_ms"`
	OffsetMs int64 `json:"offset_ms"`
}

// ClockDriftRecord is one window in which a node's clock ran at Scale
// permille. EndMs == 0 is open-ended. The offset the window accumulates stays
// after it closes: the rate returns to 1000, the reading does not snap back.
type ClockDriftRecord struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Scale   uint64 `json:"scale"`
}

// clockMonotonic is the documented rule: a wall step does not move the
// monotonic reading (real hosts keep measuring through a settimeofday), while
// drift moves both (a faster crystal makes both readings run fast).
const clockMonotonic = "step-excluded-drift-included"

// Plane is one plane's engagement.
type Plane struct {
	Declared uint64 `json:"declared"`
	Reached  uint64 `json:"reached"`
	Fired    uint64 `json:"fired"`
}

// CheckRecord is one invariant's verdict, as data.
type CheckRecord struct {
	Name   string `json:"name"`
	State  string `json:"state"` // PASS | FAIL | NA
	Detail string `json:"detail,omitempty"`
}

// NodeRecord is one simulated node: the name a bench declared, the index the
// runtime stamped on the goroutines that node started, and the identity the
// system saw for it. The record states the values, so a run can be read without
// re-deriving the defaults, and it lists only environment variable names: the
// values are the service's and never leave the bubble.
type NodeRecord struct {
	Name     string            `json:"name"`
	Index    uint32            `json:"index"`
	Identity NodeIdentityBlock `json:"identity"`
}

// NodeIdentityBlock is one node's effective identity as package os, os/user,
// runtime.NumCPU and the raw-syscall layer report it.
type NodeIdentityBlock struct {
	Hostname string   `json:"hostname"`
	PID      int      `json:"pid"`
	UID      int      `json:"uid"`
	GID      int      `json:"gid"`
	NumCPU   int      `json:"num_cpu"`
	Zone     string   `json:"zone"`
	EnvKeys  []string `json:"env_keys,omitempty"`
}

// MachinePlane is the machine plane's section: the dose counters every plane reports, plus the file charge's own account when the bench declared a cost model.
type MachinePlane struct {
	Plane
	FileIO *seam.FileIO `json:"file_io,omitempty"`
}

// Network is the transport plane's account of a run: what each link carried, how that moved over virtual time, and whether any socket escaped the simulation.
type Network struct {
	// Links is one row per labelled endpoint pair, in label order.
	Links []LinkStat `json:"links,omitempty"`
	// Series buckets the run on the schedule's own 100ms grid, so the series and the fault window
	// share an axis.
	Series []Bucket `json:"series,omitempty"`
	// Bypasses is how many addresses escaped the seam. It must be zero for a simulated run to mean
	// anything, which is why it is recorded rather than assumed.
	Bypasses int   `json:"bypasses"`
	Folded   int64 `json:"folded,omitempty"`
}

// LinkStat is one link's accounting.
type LinkStat struct {
	Link         string `json:"link"` // "<conn> -> <peer>", the labels the seam resolves addresses to
	Messages     int64  `json:"messages"`
	Bytes        int64  `json:"bytes"`
	Drops        int64  `json:"drops,omitempty"`
	MaxQueue     int64  `json:"max_queue,omitempty"`
	Delayed      int64  `json:"delayed,omitempty"`
	LatencyMsSum int64  `json:"latency_ms_sum,omitempty"`
	LatencyMsMax int64  `json:"latency_ms_max,omitempty"`
}

// Bucket is one interval of the run's traffic.
type Bucket struct {
	AtMs     int64 `json:"at_ms"`
	Messages int64 `json:"messages"`
	MaxQueue int64 `json:"max_queue,omitempty"`
}

// --- the sink ---------------------------------------------------------------------------------------

// recordRoot is the sink. DST_RECORD=<dir> is the ROOT of a run-per-directory layout; unset writes
// nothing.
func recordRoot() string { return os.Getenv("DST_RECORD") }

// runStamp renders the UTC instant at the head of a run's directory name. Second resolution and a
// fixed-width layout, so the names sort as strings into run order.
func runStamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// pathToken makes one path component out of a bench name.
func pathToken(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
	if out == "" {
		return "bench"
	}
	return out
}

// newRunDir creates and returns <root>/<bench>/<exp>/<stamp>-s<seed> for a run that starts at `at`.
func newRunDir(root, bench, exp string, seed int64, at time.Time) (string, error) {
	base := filepath.Join(root, pathToken(bench), pathToken(exp))
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("runner: creating %s: %w", base, err)
	}
	id := fmt.Sprintf("%s-s%d", runStamp(at), seed)
	for n := 1; ; n++ {
		name := id
		if n > 1 {
			name = fmt.Sprintf("%s-%d", id, n)
		}
		dir := filepath.Join(base, name)
		switch err := os.Mkdir(dir, 0o755); {
		case err == nil:
			return dir, nil
		case os.IsExist(err):
			// Taken by a run in the same second; try the next suffix.
		default:
			return "", fmt.Errorf("runner: creating %s: %w", dir, err)
		}
	}
}

type identity struct {
	commit    string
	toolchain string
	tags      string
	overlay   string
}

var (
	identityOnce  sync.Once
	identityValue identity
)

func identityOf() identity {
	identityOnce.Do(func() {
		identityValue = identity{
			toolchain: runtime.Version(),
			tags:      os.Getenv("DST_RECORD_TAGS"),
			commit:    headCommit(),
			overlay:   hashFile(os.Getenv("DST_RECORD_OVERLAY")),
		}
	})
	return identityValue
}

// headCommit is the GoDES commit this binary was built from, or empty when git
// cannot answer.
func headCommit() string {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// headCommitFiles resolves the same commit by reading .git. A failure row is
// written inside the bubble, where spawning `git` would create goroutines on
// the bench's clock; the file reads do not.
func headCommitFiles() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		git := filepath.Join(dir, ".git")
		if fi, err := os.Stat(git); err == nil {
			return readGitHead(git, fi.IsDir())
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// readGitHead resolves HEAD from a .git directory, or from the gitdir file a
// worktree uses. A failed resolution is an empty commit, not an error: a
// source tree without git history simply has no build commit to record.
func readGitHead(gitPath string, isDir bool) string {
	gitDir := gitPath
	if !isDir {
		b, err := os.ReadFile(gitPath)
		if err != nil {
			return ""
		}
		line := strings.TrimSpace(string(b))
		const prefix = "gitdir: "
		if !strings.HasPrefix(line, prefix) {
			return ""
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(filepath.Dir(gitPath), gitDir)
		}
	}
	return readGitHeadDir(gitDir)
}

func readGitHeadDir(gitDir string) string {
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(head))
	const refPrefix = "ref: "
	if !strings.HasPrefix(line, refPrefix) {
		return shortCommit(line)
	}
	ref := strings.TrimSpace(strings.TrimPrefix(line, refPrefix))
	if commit := readGitRef(gitDir, ref); commit != "" {
		return commit
	}
	// A worktree keeps its HEAD in the worktree's gitdir but its refs and
	// packed-refs in the common directory.
	common := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = strings.TrimSpace(string(b))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
		if commit := readGitRef(common, ref); commit != "" {
			return commit
		}
	}
	b, err := os.ReadFile(filepath.Join(common, "packed-refs"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == ref {
			return shortCommit(fields[0])
		}
	}
	return ""
}

func readGitRef(gitDir, ref string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(ref)))
	if err != nil {
		return ""
	}
	return shortCommit(strings.TrimSpace(string(b)))
}

// shortCommit mirrors `git rev-parse --short`: seven hexadecimal characters for
// a full object id. Anything else is empty, so a malformed HEAD does not become
// a plausible-looking commit.
func shortCommit(commit string) string {
	if len(commit) == 40 {
		for _, c := range commit {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return ""
			}
		}
		return commit[:7]
	}
	return ""
}

// hashFile is the first 12 hex characters of a file's SHA-256, or "none" when there is no such file.
// The overlay's identity matters because the runtime it patches is half of what a run is.
func hashFile(path string) string {
	if path == "" {
		return "none"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// stamp fills the process facts and the timestamp. A row written from inside
// the bubble carries the identity it resolved there.
func (r *Record) stamp() {
	id := identityOf()
	if r.buildID != nil {
		id = *r.buildID
	}
	r.Commit, r.Toolchain, r.Tags, r.Overlay = id.commit, id.toolchain, id.tags, id.overlay
	if r.At == "" {
		r.At = time.Now().UTC().Format(time.RFC3339)
	}
}

// emitRow writes one row as one pretty-printed JSON object at <runDir>/record.json.
func emitRow(r Record) error {
	root := r.RecordRoot
	if root == "" {
		root = recordRoot()
	}
	// A failure row is written from inside the bubble, where DST_RECORD is not
	// visible. Its RunDir was created before the bubble, so its existence --
	// not a second environment read -- decides whether the row has a home.
	if root == "" && r.RunDir == "" {
		return nil
	}
	r.stamp()
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("runner: encoding the record for %s@%d: %w", r.Bench, r.Seed, err)
	}
	b = append(b, '\n')
	dir := r.RunDir
	if dir == "" {
		at := time.Now()
		if r.At != "" {
			if started, perr := time.Parse(time.RFC3339, r.At); perr == nil {
				at = started
			}
		}
		exp := r.Exp
		if exp == "" {
			exp = r.Profile
		}
		if dir, err = newRunDir(root, r.Bench, exp, r.Seed, at); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, "record.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return fmt.Errorf("runner: writing %s: %w", path, err)
	}
	if len(r.timeline) > 0 {
		tpath := filepath.Join(dir, TimelineFileName)
		if err := os.WriteFile(tpath, r.timeline, 0o644); err != nil {
			return fmt.Errorf("runner: writing %s: %w", tpath, err)
		}
	}
	return nil
}

// emit is emitRow for a run that returned, reporting a failure on the run's own line.
func emitRunFailure(o Options, err error, desc string, verdicts []Verdict, details any, envelope string, regime *Regime) {
	at := ""
	if !o.startedAt.IsZero() {
		at = o.startedAt.UTC().Format(time.RFC3339)
	}
	row := Record{
		Bench:        o.BenchName,
		Seed:         o.BenchSeed,
		Arm:          o.BenchArm,
		Profile:      o.BenchProfile,
		Outcome:      "run-failed",
		Failure:      err.Error(),
		At:           at,
		Describe:     desc,
		Faults:       Faults{Armed: o.BenchArmed, Unread: "the run failed before the planes were read"},
		Details:      details,
		Regime:       regime,
		Exp:          o.exp(),
		Nodes:        nodeRecords(),
		Syscalls:     rtseam.SyscallSnapshot(),
		Sched:        schedBlock(),
		RunDir:       o.RunDir,
		RecordRoot:   o.RecordRoot,
		Pinned:       o.Pinned,
		Toolchain:    runtime.Version(),
		WallMsUnread: "written inside the bubble, where the clock is virtual",
		// The row is written inside the bubble, where the node environment
		// hides DST_RECORD_TAGS and DST_RECORD_OVERLAY. Resolve the build
		// identity now, from the names Drive captured and from .git: those are
		// file reads, not a subprocess, so they create no goroutines.
		buildID: &identity{
			toolchain: runtime.Version(),
			commit:    headCommitFiles(),
			tags:      o.RecordTags,
			overlay:   hashFile(o.RecordOverlay),
		},
	}
	verdictsInto(&row, verdicts)
	row.Envelope = envelope
	if len(o.Pinned) > 0 && !strings.Contains(row.Envelope, "pinned=") {
		row.Envelope += " pinned=" + strings.Join(o.Pinned, "+")
	}
	if row.Envelope == "" {
		row.Envelope = "describe:" + desc
	}
	row.Fingerprint = fingerprintOf(row)
	key := rowKey(row)
	if failureRowsWritten[key] {
		return
	}
	if emitErr := emitRow(row); emitErr != nil {
		fmt.Fprintf(os.Stderr, "runner: %v (after a run failure: the row is all that is left of it)\n", emitErr)
		return
	}
	failureRowsWritten[key] = true
}

// verdictsInto copies a bench's verdicts onto a row, the same way the normal path does: a failed run deserves
// the same reading as any other, and until this existed it got none.
func verdictsInto(r *Record, verdicts []Verdict) {
	for _, v := range verdicts {
		r.Checks = append(r.Checks, CheckRecord{Name: v.Name, State: v.State.String(), Detail: v.Detail})
	}
}

// emitRefusal writes a row for a run the runner REFUSED before it started anything, and returns whether the row went out.
func emitRefusal(o Options, why string) {
	if err := emitRow(Record{
		Bench:    o.BenchName,
		Seed:     o.BenchSeed,
		Arm:      o.BenchArm,
		Profile:  o.BenchProfile,
		Outcome:  "refused",
		Failure:  why,
		Describe: "the run never started: the runner refused the declaration before installing anything",
		Faults:   Faults{Armed: o.BenchArmed, Unread: "nothing was installed, so there are no counters to read"},
		Exp:      o.exp(),
		Sched:    schedBlock(),
		RunDir:   o.RunDir,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "runner: %v (refusing: %s)\n", err, why)
	}
}

// emit writes one arm's row.
func emit(t *testing.T, r Record) {
	t.Helper()
	if failureRowsWritten[rowKey(r)] {
		return
	}
	if err := emitRow(r); err != nil {
		t.Errorf("runner: %v", err)
	}
}

// failureRowsWritten names the cells whose row was written by emitRunFailure. Process-global because one
// process runs a seed's arms sequentially, which is the same reason the watchdog can name the arm it kills.
var failureRowsWritten = map[string]bool{}

// schedBlock reads the runtime's effective scheduler state for the row.
func schedBlock() *Sched {
	st, ok := rtseam.SchedSnapshot()
	if !ok {
		return nil
	}
	sc := &Sched{
		Policy:       st.Policy.String(),
		K:            st.K,
		Procs:        st.Procs,
		AsyncPreempt: st.AsyncPreempt,
		Forced:       st.Forced,
	}
	if st.Policy == rtseam.SchedPriority {
		sc.Classes = rtseam.NodePriorities()
	}
	return sc
}

// rowKey identifies one arm of one cell, which is the unit a record file may only carry once.
// The policy is part of the key: two policies at one seed are two different cells.
func rowKey(r Record) string {
	policy := ""
	if r.Sched != nil {
		policy = r.Sched.Policy
		if r.Sched.K != 0 {
			policy += fmt.Sprintf(":%d", r.Sched.K)
		}
	}
	return fmt.Sprintf("%s@%d/%s/%s/%s", r.Bench, r.Seed, r.Profile, r.Arm, policy)
}

// emitAbort is the budget path's writer.
func emitAbort(o Options) {
	row := Record{
		Bench:      o.BenchName,
		Seed:       o.BenchSeed,
		Arm:        o.BenchArm,
		Profile:    o.BenchProfile,
		Outcome:    "budget-aborted",
		Exp:        o.exp(),
		RunDir:     o.RunDir,
		RecordRoot: o.RecordRoot,
		Nodes:      nodeRecords(),
		Syscalls:   rtseam.SyscallSnapshot(),
		Sched:      schedBlock(),
		Pinned:     o.Pinned,
		// Which step it died in: the abort is written from OUTSIDE the bubble, where the bench's own
		// snapshot cannot be read safely or correctly. See Record.Phase.
		Phase: o.phaseName(),
		// The dose travelled into the watchdog, so it is known and recorded; the counters are not, and
		// saying so is the whole point of this row.
		Faults: Faults{
			Armed:  o.BenchArmed,
			Unread: fmt.Sprintf("budget %s exhausted: the planes were never read", o.Budget),
		},
		WallMs: o.elapsedMs(),
	}
	// The budget is one of the two ways a run wedges. Capture what is still
	// live from outside the bubble and judge it like any other wedge, so the
	// row says which goroutines were stuck instead of only that time ran out.
	if w := WedgeLive(); w != nil {
		row.Wedge = w
		v := wedgeVerdict(w, o.ExpectsStall)
		row.Checks = append(row.Checks, CheckRecord{Name: v.Name, State: v.State.String(), Detail: v.Detail})
		row.Fingerprint = fingerprintOf(row)
	}
	if err := emitRow(row); err != nil {
		fmt.Fprintf(os.Stderr, "runner: %v\n", err)
	}
}

// --- the structured fault account -------------------------------------------------------------------

// targetedRows is one row per fault that names a node or a link. A machine
// slot's numbers come from the runtime's own per-window counters; every other
// plane's come from the schedule, which its hooks already update.
func targetedRows(s *faults.Schedule) []TargetRow {
	if s == nil {
		return nil
	}
	slots := machine.WindowStats()
	next := 0
	var out []TargetRow
	for _, c := range s.Coverage() {
		f := c.Fault
		slot := machine.SlotSite(f.Site)
		var reached bool
		var fired uint64
		if slot {
			if next < len(slots) && slots[next].Fault == f {
				reached, fired = slots[next].ReachedFired()
			}
			next++
		}
		if f.Node == "" && f.Peer == "" {
			continue
		}
		if !slot {
			reached, fired = c.Reached, c.Fired
		}
		out = append(out, TargetRow{
			Site: string(f.Site), Kind: string(f.Kind), Node: f.Node, Peer: f.Peer,
			Armed: true, Reached: reached, Fired: fired,
		})
	}
	return out
}

// clockRecords is the schedule's node clocks as the record states them.
func clockRecords(s *faults.Schedule) []ClockRecord {
	clocks := s.NodeClocks()
	if len(clocks) == 0 {
		return nil
	}
	out := make([]ClockRecord, 0, len(clocks))
	for _, c := range clocks {
		rec := ClockRecord{
			Node:      c.Node,
			OffsetMs:  c.InitialOffset().Milliseconds(),
			Monotonic: clockMonotonic,
		}
		for _, step := range c.Steps {
			rec.Steps = append(rec.Steps, ClockStepRecord{AtMs: step.At.Milliseconds(), OffsetMs: step.Offset.Milliseconds()})
		}
		for _, drift := range c.Drift {
			rec.Drift = append(rec.Drift, ClockDriftRecord{
				StartMs: drift.Start.Milliseconds(), EndMs: drift.End.Milliseconds(), Scale: drift.Scale,
			})
		}
		out = append(out, rec)
	}
	return out
}

// coverageOf is the one place the fault planes' engagement is read.
func coverageOf(s *faults.Schedule, netPlane bool) (Faults, string) {
	if s == nil {
		return Faults{}, ""
	}
	mArmed, mReached, mFired := machine.Stats()

	var (
		tArmed, tReached, tFired uint64
		nArmed, nReached, nFired uint64
		vArmed, vReached, vFired uint64
		unreached, noPlane       []string
	)
	for _, c := range s.Coverage() {
		// The node plane is the runner's director, so the schedule's own
		// coverage is its account. It is neither a transport nor a disk fault.
		if c.Fault.Site.IsNode() {
			nArmed++
			if c.Reached {
				nReached++
			} else {
				unreached = append(unreached, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
			}
			nFired += c.Fired
			continue
		}
		// A machine-owned site's row in this ledger can never move, so it is neither a transport count
		// nor evidence of an unreached fault.
		if machine.Owns(c.Fault.Site) {
			continue
		}
		// The VFS plane is Go code, so the schedule's own coverage is its account. It needs no
		// mount to be installed, but a run that arms one and mounts nothing is refused in runArm.
		if c.Fault.Site.IsDisk() {
			vArmed++
			if c.Reached {
				vReached++
			} else {
				unreached = append(unreached, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
			}
			vFired += c.Fired
			continue
		}
		if !netPlane {
			noPlane = append(noPlane, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
			continue
		}
		tArmed++
		if c.Reached {
			tReached++
		} else {
			unreached = append(unreached, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
		}
		tFired += c.Fired
	}

	f := Faults{
		Armed:     armedOf(s),
		Declared:  tArmed + mArmed + vArmed + nArmed,
		Reached:   tReached + mReached + vReached + nReached,
		Fired:     tFired + mFired + vFired + nFired,
		Decisions: s.Decisions(),
		Transport: Plane{Declared: tArmed, Reached: tReached, Fired: tFired},
		Machine:   MachinePlane{Plane: Plane{Declared: mArmed, Reached: mReached, Fired: mFired}},
		Targeted:  targetedRows(s),
		NoPlane:   noPlane,
		Unreached: unreached,
	}
	if nArmed > 0 {
		f.Node = &Plane{Declared: nArmed, Reached: nReached, Fired: nFired}
	}
	if vArmed > 0 {
		f.VFS = &Plane{Declared: vArmed, Reached: vReached, Fired: vFired}
	}

	out := fmt.Sprintf("faults=%d/%d/%d transport=%d/%d/%d machine=%d/%d/%d",
		f.Declared, f.Reached, f.Fired, tArmed, tReached, tFired, mArmed, mReached, mFired)
	if f.Node != nil {
		out += fmt.Sprintf(" node=%d/%d/%d", nArmed, nReached, nFired)
	}
	if f.VFS != nil {
		out += fmt.Sprintf(" vfs=%d/%d/%d", vArmed, vReached, vFired)
	}
	if len(unreached) > 0 {
		out += fmt.Sprintf(" unreached=%d %v", len(unreached), unreached)
	}
	if len(noPlane) > 0 {
		out += fmt.Sprintf(" no_plane=%d %v", len(noPlane), noPlane)
	}
	return f, out
}
