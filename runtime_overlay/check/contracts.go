package overlaycheck

import (
	"sort"
	"testing"
)

// recipeContract is one row of the overlay's recipe inventory. Recipe IDs come
// from `mkpatch.py --list-recipes` and are stable for a given toolchain:
// <hook path under _seam>:<marker line>.
//
// A row either names the contract tests that prove its behaviour, is marked
// BuildOnly because omitting it breaks the overlay build before any test can
// run, or carries an Allowlist reason saying why no contract can distinguish
// its absence. There is no fourth state: the mutation gate fails on any recipe
// that survives without an allowlist reason.
type recipeContract struct {
	Recipe    string   `json:"recipe"`
	Behaviour string   `json:"behaviour"`
	Tests     []string `json:"tests,omitempty"`
	BuildOnly bool     `json:"build_only,omitempty"`
	Allowlist string   `json:"allowlist,omitempty"`
}

// removedRecipeDoc records a recipe that was deleted because the seam's own
// invariants make it unreachable. It is rendered into contracts.md so the
// deletion carries its proof where a reader looks for coverage.
type removedRecipeDoc struct {
	Recipe string
	Reason string
}

var removedRecipes = []removedRecipeDoc{
	{
		Recipe: "hooks/internal/sync/mutex.hook:57",
		Reason: "TryLock's CAS can fail only if the state changes between the load and the CAS; GOMAXPROCS=1 with asyncpreemptoff=1 leaves no preemption point between those instructions, so the branch is unreachable.",
	},
}

var recipeInventory = []recipeContract{
	{
		Recipe:    "hooks/crypto/internal/sysrand/rand.hook:22",
		Behaviour: "Declares the linkname through which crypto/internal/sysrand.Read reaches the seeded runtime fill.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/crypto/internal/sysrand/rand.hook:28",
		Behaviour: "crypto/rand.Read fills from the seeded decision stream instead of the kernel entropy source.",
		Tests:     []string{"TestContractCryptoRandSeed"},
	},
	{
		Recipe:    "hooks/internal/sync/mutex.hook:14",
		Behaviour: "Removes the original Mutex declaration so the next recipe can reinsert it below the lock-cost declarations; omitting it redeclares Mutex.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/internal/sync/mutex.hook:27",
		Behaviour: "Declares the dstLock* kinds and the linkname target dstLockWait, which every lock-cost hook calls.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/internal/sync/mutex.hook:45",
		Behaviour: "A failed TryLock on an already held or starving mutex is counted as a try.",
		Tests:     []string{"TestContractLockAccounting"},
	},
	{
		Recipe:    "hooks/internal/sync/mutex.hook:50",
		Behaviour: "Entering lockSlow is counted as contention.",
		Tests:     []string{"TestContractLockAccounting"},
	},
	{
		Recipe:    "hooks/internal/sync/mutex.hook:52",
		Behaviour: "A waiter that actually blocks after failing to acquire is counted as blocked.",
		Tests:     []string{"TestContractLockAccounting"},
	},
	{
		Recipe:    "hooks/math/rand/rand.hook:14",
		Behaviour: "Declares the linkname seed hook used by NewSource.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/math/rand/rand.hook:20",
		Behaviour: "NewSource derives its seed from the calling goroutine's decision stream, so clock-seeded generators are reproducible; a deliberate fixed seed survives when the seam is off.",
		Tests:     []string{"TestContractMathRandSeed"},
	},
	{
		Recipe:    "faulthooks/math/rand/rand.hook:12",
		Behaviour: "Declares the linkname collapse predicate used by NewSource under fault injection.",
		BuildOnly: true,
	},
	{
		Recipe:    "faulthooks/math/rand/rand.hook:19",
		Behaviour: "When the seed-collapse fault is active, every NewSource seed collapses to one, so independent generators agree.",
		Tests:     []string{"TestContractFaultSeedCollapse"},
	},
	{
		Recipe:    "hooks/net/dial.hook:19",
		Behaviour: "DialContext calls the registered dial hook and returns its conn and error when claimed; declined addresses fall through to the kernel.",
		Tests:     []string{"TestContractNetNeutral", "TestContractNetDialRoutes", "TestContractNetDialConcurrent"},
	},
	{
		Recipe:    "hooks/net/dial.hook:23",
		Behaviour: "ListenConfig.Listen calls the registered listen hook and returns its listener when claimed; declined addresses fall through to the kernel.",
		Tests:     []string{"TestContractNetNeutral", "TestContractNetListenRoutes"},
	},
	{
		Recipe:    "hooks/runtime/chan.hook:20",
		Behaviour: "An open channel first touched from inside a bubble is adopted by that bubble before the cross-bubble guard, so send, receive and close on package-init channels are bubble-idle; a channel already closed before any bubble (context.closedchan) stays pre-bubble and usable from every bubble.",
		Tests:     []string{"TestContractChanAdoption", "TestContractChanClosedAdoption"},
	},
	{
		Recipe:    "hooks/runtime/malloc.hook:9",
		Behaviour: "The heap base is drawn from DSTSEED instead of the host-seeded bootstrap generator, so every allocation address is a function of the seed and address-ordered work (a pointer tiebreak, a struct map key holding a pointer) is reproducible.",
		Tests:     []string{"TestContractHeapAddressDeterminism"},
	},
	{
		Recipe:    "hooks/runtime/malloc.hook:11",
		Behaviour: "With DST_AUTOGC=1, every allocation by a bubble goroutine adds its size class to the trigger's count, and the allocation that crosses the next step starts a cycle.",
		Tests:     []string{"TestContractAutoGC"},
	},
	{
		Recipe:    "hooks/runtime/iface.hook:17",
		Behaviour: "With DST_AUTOGC=1, itab table growth is allocated without counting toward the trigger: the runtime builds it for whichever goroutine needs it first.",
		Allowlist: "reachable only with DST_AUTOGC=1; which goroutine builds a lazy runtime cache entry first is a host race, so counting it moves a cycle by one allocation only across processes under host load, which make check-autogc catches, not as an in-process result",
	},
	{
		Recipe:    "hooks/runtime/iface.hook:19",
		Behaviour: "With DST_AUTOGC=1, a type-assertion cache is allocated without counting toward the trigger: the runtime builds it for whichever goroutine needs it first.",
		Allowlist: "reachable only with DST_AUTOGC=1; which goroutine builds a lazy runtime cache entry first is a host race, so counting it moves a cycle by one allocation only across processes under host load, which make check-autogc catches, not as an in-process result",
	},
	{
		Recipe:    "hooks/runtime/iface.hook:21",
		Behaviour: "With DST_AUTOGC=1, an interface-switch cache is allocated without counting toward the trigger: the runtime builds it for whichever goroutine needs it first.",
		Allowlist: "reachable only with DST_AUTOGC=1; which goroutine builds a lazy runtime cache entry first is a host race, so counting it moves a cycle by one allocation only across processes under host load, which make check-autogc catches, not as an in-process result",
	},
	{
		Recipe:    "hooks/runtime/lock_spinbit.hook:14",
		Behaviour: "mutexSampleContention refuses to sample while the seam is active, so contention profiling cannot perturb a simulated run.",
		Tests:     []string{"TestContractMutexProfileOff"},
	},
	{
		Recipe:    "hooks/runtime/lock_spinbit.hook:20",
		Behaviour: "The random anti-starvation tail wake is pinned off while the seam is active.",
		Allowlist: "reachable; no deterministic observable effect: the tail wake only chooses which parked waiter is woken, which is a scheduler race rather than a result",
	},
	{
		Recipe:    "hooks/runtime/mgc.hook:14",
		Behaviour: "Automatic GC triggers are ignored while the seam is active; an explicit GC cycle still runs. With DST_AUTOGC=1, a trigger raised by a bubble goroutine starts a cycle.",
		Tests:     []string{"TestContractGCSuppressed", "TestContractAutoGC"},
	},
	{
		Recipe:    "hooks/runtime/mgc.hook:18",
		Behaviour: "The background sweep goroutine is not woken while the seam is active.",
		Allowlist: "reachable; no observable effect: the background sweep only changes when free spans are reused; no deterministic program-visible result names it at one P",
	},
	{
		Recipe:    "hooks/runtime/mgc.hook:20",
		Behaviour: "With DST_AUTOGC=1, the heap trigger passes only for dstAutoGCAlloc's call, once the program's allocation count crosses the next step; the runtime's live-heap total never starts a cycle.",
		Tests:     []string{"TestContractAutoGC"},
	},
	{
		Recipe:    "hooks/runtime/mgc.hook:25",
		Behaviour: "With DST_AUTOGC=1, an automatic cycle stops the world for marking and sweeps every span before the program resumes, so the mark worker's scheduling, assists and proportional sweep never interleave with program goroutines.",
		Tests:     []string{"TestContractAutoGC"},
	},
	{
		Recipe:    "hooks/runtime/mgcscavenge.hook:14",
		Behaviour: "scavengerState.ready does not arm sysmon's scavenger wake while the seam is active.",
		Allowlist: "reachable; no observable effect: defense in depth around one background goroutine, and the other two scavenger guards still keep it off when this one is omitted",
	},
	{
		Recipe:    "hooks/runtime/mgcscavenge.hook:20",
		Behaviour: "scavengerState.wake does not unpark the scavenger while the seam is active.",
		Allowlist: "reachable; no observable effect: defense in depth around one background goroutine, and the other two scavenger guards still keep it off when this one is omitted",
	},
	{
		Recipe:    "hooks/runtime/mgcscavenge.hook:24",
		Behaviour: "The background scavenger goroutine parks forever on select{} under the seam, so it cannot inject a ready event.",
		Allowlist: "reachable; no observable effect: defense in depth around one background goroutine, and the other two scavenger guards still keep it off when this one is omitted",
	},
	{
		Recipe:    "hooks/runtime/proc.hook:14",
		Behaviour: "gopark records a trace park event, stamps the goroutine's blocking PC for leak attribution (and the wedge block's blocked_in site), and applies the DSSWEEP switch delay.",
		Tests:     []string{"TestContractTraceEvents", "TestContractIdentityLeak", "TestContractSwitchDelay", "TestContractWedgeLockCycle", "TestContractWedgeChannel"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:18",
		Behaviour: "schedinit reads DSTSEED (default 42, 0 off), DSTSCHED (fifo|seeded|lifo|priority|randprio:K|pct:d, unknown or an out-of-range parameter fatal), pct's DSTPCTSTEPS step budget (missing or malformed fatal), the feature gates, and DSSWEEP, failing closed on malformed values.",
		Tests:     []string{"TestContractSeedEnv", "TestContractFeatureGates", "TestContractSchedPolicies", "TestContractSchedRandPrio", "TestContractSchedPCT", "TestContractSchedPCTInvalid", "TestContractSwitchDelay"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:122",
		Behaviour: "schedinit reads DSTSEED from the raw environment before maps.AlgInit, so the process-wide map hash key is seeded before the first map exists.",
		Tests:     []string{"TestContractMapHashCrossProcess"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:127",
		Behaviour: "The bootstrapRand draws made by maps.AlgInit are bracketed as map hash key draws, so hashkey and aeskeysched are seeded while every other bootstrap draw stays stock.",
		Tests:     []string{"TestContractMapHashCrossProcess"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/map.hook:2",
		Behaviour: "The generic map get, lookup, PutSlot and grow paths hash a pointer key, and the pointer-bearing parts of a struct or array key, by virtual identity instead of address, so a key inserted before a grow is found after it.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/map.hook:4",
		Behaviour: "Growing a small map into a table rehashes each moved pointer key, or pointer field in a struct key, by its virtual identity, so the moved entry stays findable.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/runtime.hook:2",
		Behaviour: "The generic runtime map access and assign paths hash a pointer key, or a struct key containing one, by its virtual identity, so they agree with each other and with the fast paths.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/runtime_fast64.hook:2",
		Behaviour: "The fast64 map access and assign paths hash an eight-byte pointer key, or an eight-byte struct key holding one, by its virtual identity instead of its address.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/runtime_fast64.hook:10",
		Behaviour: "The fast64 pointer-key assign path hashes the pointer, or the pointer field of the eight-byte key, by its virtual identity, so an insert agrees with the generic lookup that finds it.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/table.hook:2",
		Behaviour: "Rehashing after tombstone pruning hashes each moved pointer key, or pointer field in a struct key, by its virtual identity, so a delete followed by a grow cannot lose an entry.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/internal/runtime/maps/table.hook:4",
		Behaviour: "Table split and grow rehash each moved pointer key, or pointer field in a struct key, by its virtual identity, so a map remains consistent across growth.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/runtime/alg.hook:2",
		Behaviour: "typehash hashes every pointer a value contains by its virtual identity: a pointer, unsafe pointer, channel, map or func, and the pointer fields of a struct or array held in an interface or a reflected map. An interface key holding one (the context-cancellation child set is one) is ordered by the seed rather than by the address.",
		Tests:     []string{"TestContractPointerMapHashCrossProcess", "TestContractPointerIdentityOverflow"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:35",
		Behaviour: "goready records a trace ready event whose parent is the waking goroutine.",
		Tests:     []string{"TestContractTraceEvents"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:43",
		Behaviour: "A goroutine's identity-table entry is freed when it exits.",
		Tests:     []string{"TestContractIdentityLeak"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:45",
		Behaviour: "entersyscall counts a real syscall made while a bubble is in scope.",
		Tests:     []string{"TestContractClockEscapes"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:47",
		Behaviour: "A new goroutine inherits a seed from its parent's stream and is registered in the identity table with its spawn PC; the wedge table starts a row for it in the same slot.",
		Tests:     []string{"TestContractIdentityLeak", "TestContractWedgeLockCycle", "TestContractWedgeChannel", "TestContractWedgeBudget"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:131",
		Behaviour: "A new goroutine inherits its parent's simulated node, so one node scope covers the whole spawn tree it starts.",
		Tests:     []string{"TestContractNodeInheritance", "TestContractCPUMaxRunnable", "TestContractCPURecord", "TestContractSchedRunnableMax", "TestContractNodeSiblings", "TestContractNodeUnlabelled", "TestContractScheduledNodeCrashProcess", "TestContractScheduledNodeCrashHost", "TestContractNodeFaultDeterminism"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:133",
		Behaviour: "When the seam is active, schedinit forces one P and turns async preemption off before procresize, records whether it had to override the host, and stops the automatic GOMAXPROCS updater from undoing it.",
		Tests:     []string{"TestContractSchedForcedOneP"},
	},
	{
		Recipe:    "hooks/runtime/synctest.hook:23",
		Behaviour: "With the opt-in CPU clock (DSTCPUCLOCK=1 or the cpu.clock pin), every bubble clock advance, after the fault transform, is delayed to the end of the CPU charged so far, so a timer fires at max(its deadline, the charged work before it) and never early; off by default, it returns the advance unchanged.",
		Tests:     []string{"TestContractCPUClockWake", "TestContractCPUClockAcrossProcesses", "TestContractCPUClockOffNeutral", "TestContractCPUClockRecord", "TestContractCPUClockFaultClock"},
	},
	{
		Recipe:    "hooks/runtime/synctest.hook:26",
		Behaviour: "When synctest decides a bubble is deadlocked, the runtime captures every live goroutine in it before the panic: node, status, wait reason, spawn and park sites, and virtual time blocked, so the runner can write a wedge block instead of only an outcome.",
		Tests:     []string{"TestContractWedgeLockCycle", "TestContractWedgeChannel", "TestContractWedgeHealthy"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:153",
		Behaviour: "execute advances pct's global scheduling-decision counter and demotes the goroutine the single P is about to run when the counter reaches one of the drawn change points.",
		Tests:     []string{"TestContractSchedPCT"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:155",
		Behaviour: "newproc1 records a pct goroutine's spawn ordinal, the tie-break that makes two equal random initial keys a strict order rather than a ready-order tie.",
		Tests:     []string{"TestContractSchedPCT"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:157",
		Behaviour: "findRunnable's every-61-ticks fairness branch is skipped under pct, so it cannot run a lower-priority global-queue goroutine around runqget's comparison of the local and global queues.",
		Tests:     []string{"TestContractSchedPCTGlobal"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:149",
		Behaviour: "gopark charges one dispatch to the parking goroutine's node and goroutine in the CPU ledger; with every rate zero the ledger still counts and no decision moves.",
		Tests:     []string{"TestContractCPUCountsTimesRates", "TestContractCPUZeroRatesNeutral", "TestContractCPURecord"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:151",
		Behaviour: "casgstatus counts a node's runnable goroutines on every transition into and out of _Grunnable, so the CPU ledger reports the most that were runnable at once; it also keeps the wedge row's status, wait reason and virtual wait start current, and records the goroutine ledger's per-bucket runnable maximum and blocked-by-reason counts on the node that was charged.",
		Tests:     []string{"TestContractCPUMaxRunnable", "TestContractWedgeBudget", "TestContractSchedWaitReasons", "TestContractSchedRunnableMax", "TestContractSchedBuckets"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:53",
		Behaviour: "newproc emits a trace spawn event carrying the child seed and goid.",
		Tests:     []string{"TestContractTraceEvents"},
	},
	{
		Recipe:    "hooks/os/sys.hook:6",
		Behaviour: "os.Hostname returns the calling goroutine's declared node hostname instead of the host's /proc/sys/kernel/hostname (or the platform's uname fallback).",
		Tests:     []string{"TestContractNodeHostname", "TestContractNodeIdentityAcrossProcesses"},
	},
	{
		Recipe:    "hooks/os/user/lookup.hook:7",
		Behaviour: "os/user.Current, and LookupId of the current uid, return the node's fixed user; the common wrapper sits above both the cgo and pure-Go lookups.",
		Tests:     []string{"TestContractNodeUser", "TestContractNodeIdentityAcrossProcesses"},
	},
	{
		Recipe:    "hooks/runtime/debug.hook:6",
		Behaviour: "runtime.NumCPU returns the node's declared CPU count instead of the host's startup count, without changing the default GOMAXPROCS.",
		Tests:     []string{"TestContractNodeNumCPU", "TestContractNodeIdentityAcrossProcesses"},
	},
	{
		Recipe:    "hooks/time/zoneinfo.hook:7",
		Behaviour: "time.Local resolves to the node's fixed zone inside a bubble, so a host TZ or /etc/localtime is ignored.",
		Tests:     []string{"TestContractNodeTimeLocal", "TestContractNodeIdentityAcrossProcesses"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:55",
		Behaviour: "sysmon skips its wall-clock-driven work (retake/preempt, forcegc, netpoll, scavenger wake) while the seam is active.",
		Tests:     []string{"TestContractSysmonOff"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:70",
		Behaviour: "runqput applies the selected policy: fifo suppresses runnext (ready order), seeded flips the seeded runnext coin, lifo always uses runnext so the newest-ready goroutine runs next, priority suppresses runnext, randprio suppresses runnext and makes the goroutine's one-shot promotion/demotion draw, and pct suppresses runnext.",
		Tests:     []string{"TestContractSchedPolicies", "TestContractSchedLIFO", "TestContractSchedPriority", "TestContractSchedRandPrio", "TestContractSchedPCT"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:135",
		Behaviour: "newproc1 gives a new goroutine its run-queue priority: its node's entry in the priority table under priority, a seeded level under randprio, and a seeded 64-bit key above every change-point level under pct.",
		Tests:     []string{"TestContractSchedPriority", "TestContractSchedRandPrio", "TestContractSchedPCT"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:137",
		Behaviour: "Under priority, randprio and pct, runqget takes the goroutine of the highest priority instead of the head; under pct it also compares the global run queue, where a local overflow moves part of the runnable set.",
		Tests:     []string{"TestContractSchedPriority", "TestContractSchedRandPrio", "TestContractSchedPCT"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:98",
		Behaviour: "runqputslow's batch shuffle runs under the seam, not only under race mode.",
		Tests:     []string{"TestContractRunQueueShuffle"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:104",
		Behaviour: "runqputslow's batch shuffle draws from the seeded stream instead of cheaprandn.",
		Tests:     []string{"TestContractRunQueueShuffle"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:110",
		Behaviour: "runqputbatch's local-queue shuffle runs under the seam, not only under race mode.",
		Tests:     []string{"TestContractRunQueueShuffle"},
	},
	{
		Recipe:    "hooks/runtime/proc.hook:116",
		Behaviour: "runqputbatch's local-queue shuffle draws from the seeded stream.",
		Tests:     []string{"TestContractRunQueueShuffle"},
	},
	{
		Recipe:    "faulthooks/runtime/proc.hook:14",
		Behaviour: "A run-queue put selected by the strand fault drops the goroutine, so the work it owed never completes.",
		Tests:     []string{"TestContractFaultStrand"},
	},
	{
		Recipe:    "faulthooks/runtime/proc.hook:19",
		Behaviour: "Before the scheduler executes a goroutine, one whose node has an open pause window is moved off the run queue to the node's held list with the node-paused wait reason; the thaw makes every held goroutine runnable, so a paused node runs nothing inside its window and resumes exactly at its end.",
		Tests:     []string{"TestContractNodePause", "TestContractScheduledNodePause", "TestContractNodeFaultDeterminism", "TestContractNodePauseThenWedge"},
	},
	{
		Recipe:    "hooks/runtime/rand.hook:28",
		Behaviour: "runtime.rand draws from the seeded stream; math/rand's global source consumes it.",
		Tests:     []string{"TestContractMathRandSeed"},
	},
	{
		Recipe:    "hooks/runtime/rand.hook:32",
		Behaviour: "maps_rand draws from the seeded stream, so map iteration order is reproducible.",
		Tests:     []string{"TestContractMapSeed"},
	},
	{
		Recipe:    "hooks/runtime/rand.hook:48",
		Behaviour: "bootstrapRand inside maps.AlgInit derives the map hash key from DSTSEED instead of host entropy, so map bucket placement is reproducible across processes.",
		Tests:     []string{"TestContractMapHashCrossProcess"},
	},
	{
		Recipe:    "hooks/runtime/rand.hook:36",
		Behaviour: "runtime.cheaprand draws from the seeded stream.",
		Tests:     []string{"TestContractCheapRandSeed"},
	},
	{
		Recipe:    "hooks/runtime/rand.hook:40",
		Behaviour: "runtime.cheaprandu64 draws from the seeded stream (go1.27 shape).",
		Tests:     []string{"TestContractCheapRandSeed"},
	},
	{
		Recipe:    "hooks/runtime/rand.hook:44",
		Behaviour: "runtime.cheaprand64 draws from the seeded stream (go<1.27 shape).",
		Allowlist: "version-guarded off on go1.27.x; the go1.27 recipe at line 40 carries the same intent on this toolchain",
	},
	{
		Recipe:    "hooks/runtime/runtime2.hook:14",
		Behaviour: "Adds the per-g seed, simulated node index, priority and spawn-ordinal fields, per-site decision counters, identity slot, switch-delay counter, node-pause hold list and the transport wait mark to the g struct; the mark takes existing tail padding, so g's size is unchanged.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/runtime/runtime2.hook:62",
		Behaviour: "Mutex and RWMutex waits are idle in a synctest bubble, so the clock can advance while a goroutine waits for a lock; a goroutine held by a node.pause window is idle too, so a bubble whose only work is paused advances to the window's thaw instead of deadlocking.",
		Tests:     []string{"TestContractMutexWaitIdle", "TestContractSchedWaitReasons", "TestContractNodePause", "TestContractScheduledNodePause", "TestContractNodeFaultDeterminism", "TestContractNodePauseThenWedge"},
	},
	{
		Recipe:    "hooks/runtime/runtime2.hook:72",
		Behaviour: "Declares the node-paused wait reason, the label a frozen goroutine carries in a wedge block and in synctest's idle test.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/runtime/runtime2.hook:78",
		Behaviour: "Names the node-paused wait reason \"node paused\" for the wedge block.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/runtime/select.hook:19",
		Behaviour: "select's case choice draws from the seeded stream.",
		Tests:     []string{"TestContractSelectSeed"},
	},
	{
		Recipe:    "hooks/runtime/select.hook:21",
		Behaviour: "An open select case's channel is adopted into the current bubble before idleness is computed; a case already closed before any bubble stays pre-bubble.",
		Tests:     []string{"TestContractSelectAdoption", "TestContractSelectClosedAdoption"},
	},
	{
		Recipe:    "hooks/runtime/time.hook:13",
		Behaviour: "The timer heap's tie-break order draws from the seeded stream.",
		Tests:     []string{"TestContractTimerOrder"},
	},
	{
		Recipe:    "hooks/runtime/time.hook:15",
		Behaviour: "Adds the arming node to the runtime timer struct, so a fire can be attributed to the node that set the timer rather than to the unlabelled timer goroutine.",
		BuildOnly: true,
	},
	{
		Recipe:    "hooks/runtime/time.hook:21",
		Behaviour: "Every timer arming (NewTimer, Reset, time.Sleep and a re-armed ticker) records the calling goroutine's simulated node on the timer.",
		Tests:     []string{"TestContractSchedTimerFires", "TestContractSchedBuckets"},
	},
	{
		Recipe:    "hooks/runtime/time.hook:23",
		Behaviour: "A bubble timer that fires increments the goroutine ledger's timer count for the node that armed it, in the bucket of the fire; a host timer is not counted.",
		Tests:     []string{"TestContractSchedTimerFires", "TestContractSchedBuckets"},
	},
	{
		Recipe:    "faulthooks/runtime/time.hook:14",
		Behaviour: "Sleep and timer deadlines are scaled by the active deadline fault.",
		Tests:     []string{"TestContractFaultDeadlineScale"},
	},
	{
		Recipe:    "faulthooks/runtime/time.hook:16",
		Behaviour: "A timer arming selected by the drop fault is pushed to maxWhen, deferring the deadline instead of hanging.",
		Tests:     []string{"TestContractFaultTimerDrop"},
	},
	{
		Recipe: "faulthooks/runtime/time.hook:20",
		Behaviour: "time.Now reads the calling node's declared clock: a step moves only its wall reading, drift moves its " +
			"wall and monotonic readings, and a node with no clock keeps the stock synctest reading.",
		Tests: []string{"TestContractNodeClockOffset", "TestContractNodeClockStep", "TestContractNodeClockDriftPersists",
			"TestContractNodeClockDriftTimers", "TestContractNodeClockWindowStats", "TestContractNodeClockAcrossProcesses"},
	},
	{
		Recipe: "faulthooks/runtime/time.hook:30",
		Behaviour: "A timer, ticker or sleep armed on a drifting node has its deadline and period stretched by that node's rate, " +
			"so a 1s timer on a 2000 permille node fires after 500ms of shared time.",
		Tests: []string{"TestContractNodeClockDriftTimers", "TestContractNodeClockTimerArms", "TestContractNodeClockTicker",
			"TestContractNodeClockAcrossProcesses"},
	},
	{
		Recipe:    "faulthooks/runtime/time.hook:32",
		Behaviour: "Reset re-arms a timer by the resetting node's drift, not by the rate in force when the timer was created.",
		Tests:     []string{"TestContractNodeClockTimerReset"},
	},
	{
		Recipe:    "hooks/runtime/time_nofake.hook:14",
		Behaviour: "nanotime reads the bubble clock, including runtime work on the system stack on behalf of a bubble goroutine.",
		Tests:     []string{"TestContractBubbleTime"},
	},
	{
		Recipe:    "faulthooks/internal/poll/fd_fsync_posix.hook:10",
		Behaviour: "FD.Fsync enters the durability site and deduplicates the underlying syscall charge, so one fsync is counted once.",
		Allowlist: "reachable; no observable effect: on linux/amd64 os.File.Sync reaches syscall.Fsync, whose own recipe still applies the delay and counts the operation",
	},
	{
		Recipe:    "faulthooks/internal/poll/fd_unix.hook:10",
		Behaviour: "FD.Read applies the machine.io delay/fail action.",
		Tests:     []string{"TestContractFaultIORead"},
	},
	{
		Recipe:    "faulthooks/internal/poll/fd_unix.hook:15",
		Behaviour: "FD.Pread applies the machine.io delay/fail action.",
		Tests:     []string{"TestContractFaultIOPread"},
	},
	{
		Recipe:    "faulthooks/internal/poll/fd_unix.hook:20",
		Behaviour: "FD.Write applies the machine.io delay/fail action.",
		Tests:     []string{"TestContractFaultIOWrite"},
	},
	{
		Recipe:    "faulthooks/internal/poll/fd_unix.hook:25",
		Behaviour: "FD.Pwrite applies the machine.io delay/fail action.",
		Tests:     []string{"TestContractFaultIOPwrite"},
	},
	{
		Recipe:    "faulthooks/runtime/sema.hook:14",
		Behaviour: "A semaphore release selected by the lost-wake fault skips the wake, stranding a waiter.",
		Tests:     []string{"TestContractFaultLostWake"},
	},
	{
		Recipe:    "faulthooks/runtime/synctest.hook:14",
		Behaviour: "Initializes the fault base when a bubble starts, so window offsets are relative to bubble time.",
		Allowlist: "reachable; no observable effect: the same base is initialized lazily by the first fault hook, so no deterministic probe distinguishes the two orders",
	},
	{
		Recipe:    "faulthooks/runtime/synctest.hook:16",
		Behaviour: "Every bubble clock advance goes through the fault transform, applying clock scale and clock skew.",
		Tests:     []string{"TestContractFaultClockScale", "TestContractFaultSkew", "TestContractCPUClockFaultClock"},
	},
	{
		Recipe:    "faulthooks/syscall/syscall_linux.hook:12",
		Behaviour: "Syscall counts and prices file traps crossing the raw syscall funnel.",
		Tests:     []string{"TestContractFaultTrapSyscall"},
	},
	{
		Recipe:    "faulthooks/syscall/syscall_linux.hook:15",
		Behaviour: "Syscall6 counts and prices file traps crossing the raw syscall funnel.",
		Tests:     []string{"TestContractFaultTrapSyscall6"},
	},
	{
		Recipe:    "faulthooks/syscall/zsyscall_linux_amd64.hook:11",
		Behaviour: "Fdatasync enters the durability site directly, so stores that bypass package os still see fsync faults.",
		Tests:     []string{"TestContractFaultRawFsync"},
	},
	{
		Recipe:    "faulthooks/syscall/zsyscall_linux_amd64.hook:16",
		Behaviour: "Fsync enters the durability site directly, so stores that bypass package os still see fsync faults.",
		Tests:     []string{"TestContractFaultRawFsync"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux.hook:12",
		Behaviour: "RawSyscall6 is the one raw-syscall funnel on linux/amd64: virtualised traps answer from the bubble clock and the node, unknown traps are counted by number, and every other path stays stock.",
		Tests: []string{
			"TestContractSyscallClockGettime",
			"TestContractSyscallTime",
			"TestContractSyscallGetrandom",
			"TestContractSyscallUname",
			"TestContractSyscallRawIdentity",
			"TestContractSyscallUnknownReport",
			"TestContractSyscallIdentityCrossProcess",
			"TestContractSyscallStockOutsideBubble",
		},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux_amd64.hook:7",
		Behaviour: "Gettimeofday, which reaches the kernel through assembly on linux/amd64, returns the bubble clock instead of the host's.",
		Tests:     []string{"TestContractSyscallGettimeofday"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux_amd64.hook:12",
		Behaviour: "syscall.Time returns bubble seconds, matching the raw SYS_TIME path.",
		Tests:     []string{"TestContractSyscallTime"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:8",
		Behaviour: "Getpid, which uses the rawSyscallNoError assembly path, returns 1000+node index or the node's override.",
		Tests:     []string{"TestContractSyscallGetpid", "TestContractSyscallIdentityCrossProcess", "TestContractSyscallStockOutsideBubble"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:13",
		Behaviour: "Getppid returns the node's declared parent id, default 1000.",
		Tests:     []string{"TestContractSyscallGetppid", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:18",
		Behaviour: "Gettid returns the node's declared thread id, default 1000.",
		Tests:     []string{"TestContractSyscallGettid", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:23",
		Behaviour: "Getuid returns the node's declared uid, default 1000.",
		Tests:     []string{"TestContractSyscallGetuid", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:28",
		Behaviour: "Geteuid returns the node's declared effective uid, default 1000.",
		Tests:     []string{"TestContractSyscallGeteuid", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:33",
		Behaviour: "Getgid returns the node's declared gid, default 1000.",
		Tests:     []string{"TestContractSyscallGetgid", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:38",
		Behaviour: "Getegid returns the node's declared effective gid, default 1000.",
		Tests:     []string{"TestContractSyscallGetegid", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/env_unix.hook:11",
		Behaviour: "Inside a bubble Getenv reads the calling goroutine's node environment and never the host's.",
		Tests:     []string{"TestContractSyscallEnvIsolation", "TestContractSyscallIdentityCrossProcess", "TestContractSyscallStockOutsideBubble"},
	},
	{
		Recipe:    "hooks/syscall/env_unix.hook:16",
		Behaviour: "Inside a bubble Setenv writes the calling goroutine's node environment, with the stock validation, and never calls runtimeSetenv on the host.",
		Tests:     []string{"TestContractSyscallEnvIsolation"},
	},
	{
		Recipe:    "hooks/syscall/env_unix.hook:24",
		Behaviour: "Inside a bubble Unsetenv removes a variable from the calling goroutine's node environment only.",
		Tests:     []string{"TestContractSyscallEnvIsolation"},
	},
	{
		Recipe:    "hooks/syscall/env_unix.hook:29",
		Behaviour: "Inside a bubble Environ returns the node's declared environment in sorted order, not the host's process environment.",
		Tests:     []string{"TestContractSyscallEnvIsolation", "TestContractSyscallIdentityCrossProcess"},
	},
	{
		Recipe:    "hooks/syscall/env_unix.hook:34",
		Behaviour: "Inside a bubble Clearenv empties only the calling goroutine's node environment; the host environment and other nodes keep their variables.",
		Tests:     []string{"TestContractSyscallEnvClear"},
	},
	{
		Recipe:    "hooks/os/file.hook:16",
		Behaviour: "In a bubble with a vfs interposer, OpenFile on a path under a node's mount opens the file on that mount (a descriptor on its kernel object), refuses another node's mount with vfs.ErrOtherNode, counts a path under no mount as a bypass, and answers the synthetic /proc view (self identity, cpuinfo, meminfo, diskstats) or denies and counts every other /proc path.",
		Tests:     []string{"TestContractVFSOpen", "TestContractVFSOtherNode", "TestContractVFSDroppedFsync", "TestContractVFSTornWrite", "TestContractVFSENOSPC", "TestContractVFSDiskFaultAccount", "TestContractFileCostKeysMountedPathsLogically", "TestContractFileCostFsyncChargesVirtualTime", "TestContractProcSelfIdentity", "TestContractProcUnknownCounted", "TestContractProcFDListing", "TestContractProcCPUInfoMemInfo", "TestContractProcDiskStats", "TestContractVFSLogicalStatfs"},
	},
	{
		Recipe:    "hooks/os/file.hook:20",
		Behaviour: "Mkdir (and MkdirAll and MkdirTemp through it) creates the directory on the node's mount, durable once its parent is fsynced.",
		Tests:     []string{"TestContractVFSMkdir", "TestContractVFSDirSync"},
	},
	{
		Recipe:    "hooks/os/file.hook:34",
		Behaviour: "os.ReadDir routes through the interposer's open, so /proc/self/fd is the node's synthetic descriptor listing and a mount directory is read from its mirror.",
		Tests:     []string{"TestContractProcFDListing"},
	},
	{
		Recipe:    "hooks/os/dir.hook:10",
		Behaviour: "Readdirnames on a descriptor the interposer opened for a synthetic /proc directory returns the node's current VFS descriptor names from memory, without host getdents.",
		Tests:     []string{"TestContractProcFDListing"},
	},
	{
		Recipe:    "hooks/os/dir.hook:25",
		Behaviour: "ReadDir on a descriptor the interposer opened for a synthetic /proc directory returns the node's current VFS descriptor names as directory entries from memory, without host getdents.",
		Tests:     []string{"TestContractProcFDListing"},
	},
	{
		Recipe:    "hooks/os/file.hook:27",
		Behaviour: "Rename moves a file or directory on the node's mount, durable once both parents are fsynced.",
		Tests:     []string{"TestContractVFSRename"},
	},
	{
		Recipe:    "hooks/os/file_posix.hook:5",
		Behaviour: "Chtimes sets the modification time the node's mount reports.",
		Tests:     []string{"TestContractVFSStatAcrossProcesses"},
	},
	{
		Recipe:    "hooks/os/file_unix.hook:12",
		Behaviour: "readlink routes a synthetic /proc link: /proc/self/exe (and /proc/<the node's simulated pid>/exe) is the node's stable executable path, /proc/self/fd/<n> is the logical target of a VFS descriptor, and every other /proc link is denied and counted. A name on a node's mount is EINVAL, since the mount keeps no links. A host link keeps the stock syscall.",
		Tests:     []string{"TestContractProcExeIdentity", "TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/os/file_unix.hook:5",
		Behaviour: "Remove unlinks a file or empty directory on the node's mount.",
		Tests:     []string{"TestContractVFSRemove"},
	},
	{
		Recipe:    "hooks/os/path.hook:5",
		Behaviour: "RemoveAll removes a tree on the node's mount.",
		Tests:     []string{"TestContractVFSRemoveAll"},
	},
	{
		Recipe:    "hooks/os/stat.hook:5",
		Behaviour: "Stat on a mounted path reports the virtual size and the bubble time of the last write, identically in every process; another node's path is refused, and a synthetic /proc or executable path answers with the same regular file a stat of its target reports.",
		Tests:     []string{"TestContractVFSStatAcrossProcesses", "TestContractVFSOtherNode", "TestContractProcSelfIdentity", "TestContractProcUnknownCounted", "TestContractProcExeIdentity", "TestContractProcCPUInfoMemInfo", "TestContractProcDiskStats"},
	},
	{
		Recipe:    "hooks/os/stat.hook:9",
		Behaviour: "Lstat on a mounted path reports the file, not the scratch mirror's symlink, with the virtual size and mtime; /proc/self/exe lstat is a symlink.",
		Tests:     []string{"TestContractVFSStatAcrossProcesses", "TestContractProcSelfIdentity", "TestContractProcExeIdentity"},
	},
	{
		Recipe:    "hooks/internal/poll/fd_posix.hook:4",
		Behaviour: "Ftruncate on a mounted descriptor journals the removed tail, so a crash before the next sync restores it.",
		Tests:     []string{"TestContractVFSTruncateJournal"},
	},
	{
		Recipe:    "hooks/internal/poll/fd_unix.hook:13",
		Behaviour: "Write on a mounted descriptor journals the bytes it overwrites, applies a torn-write or ENOSPC fault, so a crash before the next sync restores them.",
		Tests:     []string{"TestContractVFSWriteJournal", "TestContractVFSDroppedFsync", "TestContractVFSTornWrite", "TestContractVFSENOSPC", "TestContractVFSDiskFaultAccount", "TestContractFileCostKeysMountedPathsLogically", "TestContractFileCostFsyncChargesVirtualTime"},
	},
	{
		Recipe:    "hooks/internal/poll/fd_unix.hook:17",
		Behaviour: "Pwrite on a mounted descriptor journals the bytes it overwrites, so a crash before the next sync restores them.",
		Tests:     []string{"TestContractVFSPwriteJournal"},
	},
	{
		Recipe:    "hooks/internal/poll/fd_unix.hook:21",
		Behaviour: "Fstat ((*os.File).Stat) on a mounted descriptor reports the mount's size, mode and mtime.",
		Tests:     []string{"TestContractVFSStatAcrossProcesses"},
	},
	{
		Recipe:    "hooks/internal/poll/fd_unix.hook:25",
		Behaviour: "Closing a mounted descriptor forgets it before its number can be reused, so a later host file on that number is not routed.",
		Tests:     []string{"TestContractVFSClose"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:43",
		Behaviour: "Fdatasync on a mounted descriptor commits the file's data in the mount, so a crash keeps it.",
		Tests:     []string{"TestContractVFSFdatasync"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:50",
		Behaviour: "Fsync (os.File.Sync) on a mounted descriptor commits the file's data, or a directory's entries, in the mount, so a crash keeps them and loses what was never synced; a lost-fsync fault returns success without committing.",
		Tests:     []string{"TestContractVFSFsync", "TestContractVFSDirSync", "TestContractVFSDroppedFsync", "TestContractVFSTornWrite", "TestContractVFSDiskFaultAccount", "TestContractFileCostKeysMountedPathsLogically", "TestContractFileCostFsyncChargesVirtualTime"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:57",
		Behaviour: "Statfs on a path under a node's mount answers with the mount's fixed file system (ext4 magic, 128 GiB of 4096-byte blocks, 8Mi inodes), its free space and inodes following the mount's contents; a disk made with vfs.NewAtLogical answers at its logical name, which does not exist on the host, and a host path keeps the kernel's answer.",
		Tests:     []string{"TestContractVFSLogicalStatfs"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:64",
		Behaviour: "Chdir (os.Chdir) to a path under a node's mount is refused with EPERM and counted in the interposer's refusals: the process's working directory cannot move to a logical name the host does not have.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:70",
		Behaviour: "Fstatfs on a descriptor the interposer opened answers with its mount's fixed file system, the same answer as Statfs on its path, instead of the kernel object's (a memfd's tmpfs).",
		Tests:     []string{"TestContractVFSLogicalStatfs"},
	},
	{
		Recipe:    "hooks/syscall/zsyscall_linux_amd64.hook:77",
		Behaviour: "Truncate (os.Truncate) on a path under a node's mount cuts the mount's file, journaled like a descriptor's truncate; a directory is EISDIR.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux.hook:17",
		Behaviour: "Access on a path under a node's mount answers from the mount's own owner permission bits, and ENOENT for a missing name, instead of reaching the host.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux.hook:23",
		Behaviour: "Chmod (os.Chmod) on a path under a node's mount sets the mode the mount reports.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux.hook:29",
		Behaviour: "Chown (os.Chown) on a path under a node's mount is refused with EPERM and counted: the mount keeps no owners.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux.hook:35",
		Behaviour: "Link (os.Link) with a name on a node's mount is refused with EPERM and counted, and EXDEV between a host path and the mount: the mount keeps no hard links.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux.hook:41",
		Behaviour: "Symlink (os.Symlink) creating a name on a node's mount is refused with EPERM and counted: the mount keeps no symlinks.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/syscall/syscall_linux_amd64.hook:17",
		Behaviour: "Lchown (os.Lchown) on a path under a node's mount is refused with EPERM and counted: the mount keeps no owners.",
		Tests:     []string{"TestContractVFSPathCalls"},
	},
	{
		Recipe:    "hooks/runtime/vgetrandom_linux.hook:12",
		Behaviour: "Inside a bubble runtime.vgetrandom reports the vDSO unsupported, so golang.org/x/sys/unix and internal/syscall/unix fall back to Syscall(getrandom), which the funnel fills from the calling node's seed.",
		Tests:     []string{"TestContractXSysGetrandom"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:10",
		Behaviour: "unix.Getegid calls package syscall's virtualised Getegid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:21",
		Behaviour: "unix.Geteuid calls package syscall's virtualised Geteuid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:32",
		Behaviour: "unix.Getgid calls package syscall's virtualised Getgid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:43",
		Behaviour: "unix.Getuid calls package syscall's virtualised Getuid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:54",
		Behaviour: "unix.Statfs calls package syscall's Statfs, so a path under a node's mount answers with the mount's file system instead of reaching the host.",
		Tests:     []string{"TestContractVFSLogicalStatfs"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:75",
		Behaviour: "unix.Fstatfs calls package syscall's Fstatfs, so a descriptor on a node's mount answers with the mount's file system instead of its kernel object's.",
		Tests:     []string{"TestContractVFSLogicalStatfs"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:11",
		Behaviour: "unix.Getpid calls package syscall's virtualised Getpid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:22",
		Behaviour: "unix.Getppid calls package syscall's virtualised Getppid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:33",
		Behaviour: "unix.Gettid calls package syscall's virtualised Gettid instead of x/sys's RawSyscallNoError assembly bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:44",
		Behaviour: "unix.Getresuid reaches Syscall(SYS_GETRESUID), whose GOROOT funnel writes the node's real/effective/saved user ids, instead of the RawSyscallNoError bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:55",
		Behaviour: "unix.Getresgid reaches Syscall(SYS_GETRESGID), whose GOROOT funnel writes the node's real/effective/saved group ids, instead of the RawSyscallNoError bypass.",
		Tests:     []string{"TestContractXSysIdentity"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:11",
		Behaviour: "unix.Gettimeofday calls dstGettimeofday, which reaches the patched RawSyscall6 funnel, instead of x/sys's asm gettimeofday and the runtime VDSO symbol.",
		Tests:     []string{"TestContractXSysClock"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:24",
		Behaviour: "unix.Time calls dstTime, which reaches the patched RawSyscall6 funnel, instead of x/sys's asm gettimeofday and the runtime VDSO symbol.",
		Tests:     []string{"TestContractXSysClock"},
	},
	{
		Recipe:    "modulehooks/x-sys@v0.47.0/unix/syscall_linux.hook:8",
		Behaviour: "Declares dstGettimeofday and dstTime, the funnel-routed helpers the amd64 clock wrappers call; omitting it makes them undefined.",
		BuildOnly: true,
	},
}

// stockContractTests are compiled without the overlay (no dstseed tag). Every
// other contract is overlay-only; the gate records the split.
var stockContractTests = []string{"TestContractNetNeutral"}

var declaredContracts = map[string][]string{}

// declareContract records the recipe IDs a contract test proves, and checks
// that the test's declaration matches the committed inventory exactly. Call it
// first in every contract test; a missed or extra ID is a test failure, so the
// inventory cannot drift away from the tests that implement it.
func declareContract(t *testing.T, recipes ...string) {
	t.Helper()
	if declaredContracts == nil {
		t.Fatalf("contract registry is nil")
	}
	declaredContracts[t.Name()] = append([]string(nil), recipes...)

	entry := recipeByID()
	want := map[string]bool{}
	for _, r := range recipes {
		row, ok := entry[r]
		if !ok {
			t.Errorf("contract %s declares unknown recipe %q", t.Name(), r)
			continue
		}
		if row.BuildOnly {
			t.Errorf("contract %s declares build-only recipe %q", t.Name(), r)
		}
		if row.Allowlist != "" {
			t.Errorf("contract %s declares allowlisted recipe %q", t.Name(), r)
		}
		if !contains(row.Tests, t.Name()) {
			t.Errorf("recipe %q does not list %s as a contract", r, t.Name())
		}
		want[r] = true
	}
	expected := map[string]bool{}
	for id, row := range entry {
		if contains(row.Tests, t.Name()) {
			expected[id] = true
		}
	}
	for id := range expected {
		if !want[id] {
			t.Errorf("contract %s must declare recipe %q from the inventory", t.Name(), id)
		}
	}
}

func recipeByID() map[string]recipeContract {
	m := make(map[string]recipeContract, len(recipeInventory))
	for _, row := range recipeInventory {
		if _, dup := m[row.Recipe]; dup {
			panic("duplicate recipe in inventory: " + row.Recipe)
		}
		m[row.Recipe] = row
	}
	return m
}

func contractTestNames() []string {
	seen := map[string]bool{}
	for _, row := range recipeInventory {
		for _, test := range row.Tests {
			seen[test] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
