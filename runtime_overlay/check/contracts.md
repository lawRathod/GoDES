# Overlay recipe contracts

Generated from `contracts.go` (set `UPDATE_CONTRACTS=1` and run
`go test -run TestOverlayContractInventory .` to rewrite it).

Every recipe `mkpatch.py --list-recipes` prints appears exactly once, except
recipes recorded as removed below. A contract test asserts the observable
result the recipe exists for; a
build-only recipe is a compile prerequisite whose omission fails the
overlay build; an allowlisted recipe has a stated reason why no test can
distinguish its absence. The mutation gate (`mutation_gate.py`) omits one
recipe at a time and requires a declared contract failure, a build
failure, or an allowlist entry.

## Removed recipes

These recipes are not in the generator because the seam's invariants make
their branch unreachable. The proof is part of the record, not a silent
deletion.

| Recipe | Why it was removed |
| --- | --- |
| `hooks/internal/sync/mutex.hook:57` | TryLock's CAS can fail only if the state changes between the load and the CAS; GOMAXPROCS=1 with asyncpreemptoff=1 leaves no preemption point between those instructions, so the branch is unreachable. |

## Recipes

| Recipe | Behaviour | Contract test(s) |
| --- | --- | --- |
| `hooks/crypto/internal/sysrand/rand.hook:22` | Declares the linkname through which crypto/internal/sysrand.Read reaches the seeded runtime fill. | build-only |
| `hooks/crypto/internal/sysrand/rand.hook:28` | crypto/rand.Read fills from the seeded decision stream instead of the kernel entropy source. | TestContractCryptoRandSeed |
| `hooks/internal/sync/mutex.hook:14` | Removes the original Mutex declaration so the next recipe can reinsert it below the lock-cost declarations; omitting it redeclares Mutex. | build-only |
| `hooks/internal/sync/mutex.hook:27` | Declares the dstLock* kinds and the linkname target dstLockWait, which every lock-cost hook calls. | build-only |
| `hooks/internal/sync/mutex.hook:45` | A failed TryLock on an already held or starving mutex is counted as a try. | TestContractLockAccounting |
| `hooks/internal/sync/mutex.hook:50` | Entering lockSlow is counted as contention. | TestContractLockAccounting |
| `hooks/internal/sync/mutex.hook:52` | A waiter that actually blocks after failing to acquire is counted as blocked. | TestContractLockAccounting |
| `hooks/math/rand/rand.hook:14` | Declares the linkname seed hook used by NewSource. | build-only |
| `hooks/math/rand/rand.hook:20` | NewSource derives its seed from the calling goroutine's decision stream, so clock-seeded generators are reproducible; a deliberate fixed seed survives when the seam is off. | TestContractMathRandSeed |
| `faulthooks/math/rand/rand.hook:12` | Declares the linkname collapse predicate used by NewSource under fault injection. | build-only |
| `faulthooks/math/rand/rand.hook:19` | When the seed-collapse fault is active, every NewSource seed collapses to one, so independent generators agree. | TestContractFaultSeedCollapse |
| `hooks/net/dial.hook:19` | DialContext calls the registered dial hook and returns its conn and error when claimed; declined addresses fall through to the kernel. | TestContractNetNeutral<br>TestContractNetDialRoutes<br>TestContractNetDialConcurrent |
| `hooks/net/dial.hook:23` | ListenConfig.Listen calls the registered listen hook and returns its listener when claimed; declined addresses fall through to the kernel. | TestContractNetNeutral<br>TestContractNetListenRoutes |
| `hooks/runtime/chan.hook:20` | An open channel first touched from inside a bubble is adopted by that bubble before the cross-bubble guard, so send, receive and close on package-init channels are bubble-idle; a channel already closed before any bubble (context.closedchan) stays pre-bubble and usable from every bubble. | TestContractChanAdoption<br>TestContractChanClosedAdoption |
| `hooks/runtime/malloc.hook:9` | The heap base is drawn from DSTSEED instead of the host-seeded bootstrap generator, so every allocation address is a function of the seed and address-ordered work (a pointer tiebreak, a struct map key holding a pointer) is reproducible. | TestContractHeapAddressDeterminism |
| `hooks/runtime/malloc.hook:11` | With DST_AUTOGC=1, every allocation by a bubble goroutine adds its size class to the trigger's count, and the allocation that crosses the next step starts a cycle. | TestContractAutoGC |
| `hooks/runtime/iface.hook:17` | With DST_AUTOGC=1, itab table growth is allocated without counting toward the trigger: the runtime builds it for whichever goroutine needs it first. | allowlisted: reachable only with DST_AUTOGC=1; which goroutine builds a lazy runtime cache entry first is a host race, so counting it moves a cycle by one allocation only across processes under host load, which make check-autogc catches, not as an in-process result |
| `hooks/runtime/iface.hook:19` | With DST_AUTOGC=1, a type-assertion cache is allocated without counting toward the trigger: the runtime builds it for whichever goroutine needs it first. | allowlisted: reachable only with DST_AUTOGC=1; which goroutine builds a lazy runtime cache entry first is a host race, so counting it moves a cycle by one allocation only across processes under host load, which make check-autogc catches, not as an in-process result |
| `hooks/runtime/iface.hook:21` | With DST_AUTOGC=1, an interface-switch cache is allocated without counting toward the trigger: the runtime builds it for whichever goroutine needs it first. | allowlisted: reachable only with DST_AUTOGC=1; which goroutine builds a lazy runtime cache entry first is a host race, so counting it moves a cycle by one allocation only across processes under host load, which make check-autogc catches, not as an in-process result |
| `hooks/runtime/lock_spinbit.hook:14` | mutexSampleContention refuses to sample while the seam is active, so contention profiling cannot perturb a simulated run. | TestContractMutexProfileOff |
| `hooks/runtime/lock_spinbit.hook:20` | The random anti-starvation tail wake is pinned off while the seam is active. | allowlisted: reachable; no deterministic observable effect: the tail wake only chooses which parked waiter is woken, which is a scheduler race rather than a result |
| `hooks/runtime/mgc.hook:14` | Automatic GC triggers are ignored while the seam is active; an explicit GC cycle still runs. With DST_AUTOGC=1, a trigger raised by a bubble goroutine starts a cycle. | TestContractGCSuppressed<br>TestContractAutoGC |
| `hooks/runtime/mgc.hook:18` | The background sweep goroutine is not woken while the seam is active. | allowlisted: reachable; no observable effect: the background sweep only changes when free spans are reused; no deterministic program-visible result names it at one P |
| `hooks/runtime/mgc.hook:20` | With DST_AUTOGC=1, the heap trigger passes only for dstAutoGCAlloc's call, once the program's allocation count crosses the next step; the runtime's live-heap total never starts a cycle. | TestContractAutoGC |
| `hooks/runtime/mgc.hook:25` | With DST_AUTOGC=1, an automatic cycle stops the world for marking and sweeps every span before the program resumes, so the mark worker's scheduling, assists and proportional sweep never interleave with program goroutines. | TestContractAutoGC |
| `hooks/runtime/mgcscavenge.hook:14` | scavengerState.ready does not arm sysmon's scavenger wake while the seam is active. | allowlisted: reachable; no observable effect: defense in depth around one background goroutine, and the other two scavenger guards still keep it off when this one is omitted |
| `hooks/runtime/mgcscavenge.hook:20` | scavengerState.wake does not unpark the scavenger while the seam is active. | allowlisted: reachable; no observable effect: defense in depth around one background goroutine, and the other two scavenger guards still keep it off when this one is omitted |
| `hooks/runtime/mgcscavenge.hook:24` | The background scavenger goroutine parks forever on select{} under the seam, so it cannot inject a ready event. | allowlisted: reachable; no observable effect: defense in depth around one background goroutine, and the other two scavenger guards still keep it off when this one is omitted |
| `hooks/runtime/proc.hook:14` | gopark records a trace park event, stamps the goroutine's blocking PC for leak attribution (and the wedge block's blocked_in site), and applies the DSSWEEP switch delay. | TestContractTraceEvents<br>TestContractIdentityLeak<br>TestContractSwitchDelay<br>TestContractWedgeLockCycle<br>TestContractWedgeChannel |
| `hooks/runtime/proc.hook:18` | schedinit reads DSTSEED (default 42, 0 off), DSTSCHED (fifo|seeded|lifo|priority|randprio:K|pct:d, unknown or an out-of-range parameter fatal), pct's DSTPCTSTEPS step budget (missing or malformed fatal), the feature gates, and DSSWEEP, failing closed on malformed values. | TestContractSeedEnv<br>TestContractFeatureGates<br>TestContractSchedPolicies<br>TestContractSchedRandPrio<br>TestContractSchedPCT<br>TestContractSchedPCTInvalid<br>TestContractSwitchDelay |
| `hooks/runtime/proc.hook:122` | schedinit reads DSTSEED from the raw environment before maps.AlgInit, so the process-wide map hash key is seeded before the first map exists. | TestContractMapHashCrossProcess |
| `hooks/runtime/proc.hook:127` | The bootstrapRand draws made by maps.AlgInit are bracketed as map hash key draws, so hashkey and aeskeysched are seeded while every other bootstrap draw stays stock. | TestContractMapHashCrossProcess |
| `hooks/internal/runtime/maps/map.hook:2` | The generic map get, lookup, PutSlot and grow paths hash a pointer key, and the pointer-bearing parts of a struct or array key, by virtual identity instead of address, so a key inserted before a grow is found after it. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/internal/runtime/maps/map.hook:4` | Growing a small map into a table rehashes each moved pointer key, or pointer field in a struct key, by its virtual identity, so the moved entry stays findable. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/internal/runtime/maps/runtime.hook:2` | The generic runtime map access and assign paths hash a pointer key, or a struct key containing one, by its virtual identity, so they agree with each other and with the fast paths. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/internal/runtime/maps/runtime_fast64.hook:2` | The fast64 map access and assign paths hash an eight-byte pointer key, or an eight-byte struct key holding one, by its virtual identity instead of its address. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/internal/runtime/maps/runtime_fast64.hook:10` | The fast64 pointer-key assign path hashes the pointer, or the pointer field of the eight-byte key, by its virtual identity, so an insert agrees with the generic lookup that finds it. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/internal/runtime/maps/table.hook:2` | Rehashing after tombstone pruning hashes each moved pointer key, or pointer field in a struct key, by its virtual identity, so a delete followed by a grow cannot lose an entry. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/internal/runtime/maps/table.hook:4` | Table split and grow rehash each moved pointer key, or pointer field in a struct key, by its virtual identity, so a map remains consistent across growth. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/runtime/alg.hook:2` | typehash hashes every pointer a value contains by its virtual identity: a pointer, unsafe pointer, channel, map or func, and the pointer fields of a struct or array held in an interface or a reflected map. An interface key holding one (the context-cancellation child set is one) is ordered by the seed rather than by the address. | TestContractPointerMapHashCrossProcess<br>TestContractPointerIdentityOverflow |
| `hooks/runtime/proc.hook:35` | goready records a trace ready event whose parent is the waking goroutine. | TestContractTraceEvents |
| `hooks/runtime/proc.hook:43` | A goroutine's identity-table entry is freed when it exits. | TestContractIdentityLeak |
| `hooks/runtime/proc.hook:45` | entersyscall counts a real syscall made while a bubble is in scope. | TestContractClockEscapes |
| `hooks/runtime/proc.hook:47` | A new goroutine inherits a seed from its parent's stream and is registered in the identity table with its spawn PC; the wedge table starts a row for it in the same slot. | TestContractIdentityLeak<br>TestContractWedgeLockCycle<br>TestContractWedgeChannel<br>TestContractWedgeBudget |
| `hooks/runtime/proc.hook:131` | A new goroutine inherits its parent's simulated node, so one node scope covers the whole spawn tree it starts. | TestContractNodeInheritance<br>TestContractCPUMaxRunnable<br>TestContractCPURecord<br>TestContractSchedRunnableMax<br>TestContractNodeSiblings<br>TestContractNodeUnlabelled<br>TestContractScheduledNodeCrashProcess<br>TestContractScheduledNodeCrashHost<br>TestContractNodeFaultDeterminism |
| `hooks/runtime/proc.hook:133` | When the seam is active, schedinit forces one P and turns async preemption off before procresize, records whether it had to override the host, and stops the automatic GOMAXPROCS updater from undoing it. | TestContractSchedForcedOneP |
| `hooks/runtime/synctest.hook:23` | With the opt-in CPU clock (DSTCPUCLOCK=1 or the cpu.clock pin), every bubble clock advance, after the fault transform, is delayed to the end of the CPU charged so far, so a timer fires at max(its deadline, the charged work before it) and never early; off by default, it returns the advance unchanged. | TestContractCPUClockWake<br>TestContractCPUClockAcrossProcesses<br>TestContractCPUClockOffNeutral<br>TestContractCPUClockRecord<br>TestContractCPUClockFaultClock |
| `hooks/runtime/synctest.hook:26` | When synctest decides a bubble is deadlocked, the runtime captures every live goroutine in it before the panic: node, status, wait reason, spawn and park sites, and virtual time blocked, so the runner can write a wedge block instead of only an outcome. | TestContractWedgeLockCycle<br>TestContractWedgeChannel<br>TestContractWedgeHealthy |
| `hooks/runtime/proc.hook:153` | execute advances pct's global scheduling-decision counter and demotes the goroutine the single P is about to run when the counter reaches one of the drawn change points. | TestContractSchedPCT |
| `hooks/runtime/proc.hook:155` | newproc1 records a pct goroutine's spawn ordinal, the tie-break that makes two equal random initial keys a strict order rather than a ready-order tie. | TestContractSchedPCT |
| `hooks/runtime/proc.hook:157` | findRunnable's every-61-ticks fairness branch is skipped under pct, so it cannot run a lower-priority global-queue goroutine around runqget's comparison of the local and global queues. | TestContractSchedPCTGlobal |
| `hooks/runtime/proc.hook:149` | gopark charges one dispatch to the parking goroutine's node and goroutine in the CPU ledger; with every rate zero the ledger still counts and no decision moves. | TestContractCPUCountsTimesRates<br>TestContractCPUZeroRatesNeutral<br>TestContractCPURecord |
| `hooks/runtime/proc.hook:151` | casgstatus counts a node's runnable goroutines on every transition into and out of _Grunnable, so the CPU ledger reports the most that were runnable at once; it also keeps the wedge row's status, wait reason and virtual wait start current, and records the goroutine ledger's per-bucket runnable maximum and blocked-by-reason counts on the node that was charged. | TestContractCPUMaxRunnable<br>TestContractWedgeBudget<br>TestContractSchedWaitReasons<br>TestContractSchedRunnableMax<br>TestContractSchedBuckets |
| `hooks/runtime/proc.hook:53` | newproc emits a trace spawn event carrying the child seed and goid. | TestContractTraceEvents |
| `hooks/os/sys.hook:6` | os.Hostname returns the calling goroutine's declared node hostname instead of the host's /proc/sys/kernel/hostname (or the platform's uname fallback). | TestContractNodeHostname<br>TestContractNodeIdentityAcrossProcesses |
| `hooks/os/user/lookup.hook:7` | os/user.Current, and LookupId of the current uid, return the node's fixed user; the common wrapper sits above both the cgo and pure-Go lookups. | TestContractNodeUser<br>TestContractNodeIdentityAcrossProcesses |
| `hooks/runtime/debug.hook:6` | runtime.NumCPU returns the node's declared CPU count instead of the host's startup count, without changing the default GOMAXPROCS. | TestContractNodeNumCPU<br>TestContractNodeIdentityAcrossProcesses |
| `hooks/time/zoneinfo.hook:7` | time.Local resolves to the node's fixed zone inside a bubble, so a host TZ or /etc/localtime is ignored. | TestContractNodeTimeLocal<br>TestContractNodeIdentityAcrossProcesses |
| `hooks/runtime/proc.hook:55` | sysmon skips its wall-clock-driven work (retake/preempt, forcegc, netpoll, scavenger wake) while the seam is active. | TestContractSysmonOff |
| `hooks/runtime/proc.hook:70` | runqput applies the selected policy: fifo suppresses runnext (ready order), seeded flips the seeded runnext coin, lifo always uses runnext so the newest-ready goroutine runs next, priority suppresses runnext, randprio suppresses runnext and makes the goroutine's one-shot promotion/demotion draw, and pct suppresses runnext. | TestContractSchedPolicies<br>TestContractSchedLIFO<br>TestContractSchedPriority<br>TestContractSchedRandPrio<br>TestContractSchedPCT |
| `hooks/runtime/proc.hook:135` | newproc1 gives a new goroutine its run-queue priority: its node's entry in the priority table under priority, a seeded level under randprio, and a seeded 64-bit key above every change-point level under pct. | TestContractSchedPriority<br>TestContractSchedRandPrio<br>TestContractSchedPCT |
| `hooks/runtime/proc.hook:137` | Under priority, randprio and pct, runqget takes the goroutine of the highest priority instead of the head; under pct it also compares the global run queue, where a local overflow moves part of the runnable set. | TestContractSchedPriority<br>TestContractSchedRandPrio<br>TestContractSchedPCT |
| `hooks/runtime/proc.hook:98` | runqputslow's batch shuffle runs under the seam, not only under race mode. | TestContractRunQueueShuffle |
| `hooks/runtime/proc.hook:104` | runqputslow's batch shuffle draws from the seeded stream instead of cheaprandn. | TestContractRunQueueShuffle |
| `hooks/runtime/proc.hook:110` | runqputbatch's local-queue shuffle runs under the seam, not only under race mode. | TestContractRunQueueShuffle |
| `hooks/runtime/proc.hook:116` | runqputbatch's local-queue shuffle draws from the seeded stream. | TestContractRunQueueShuffle |
| `faulthooks/runtime/proc.hook:14` | A run-queue put selected by the strand fault drops the goroutine, so the work it owed never completes. | TestContractFaultStrand |
| `faulthooks/runtime/proc.hook:19` | Before the scheduler executes a goroutine, one whose node has an open pause window is moved off the run queue to the node's held list with the node-paused wait reason; the thaw makes every held goroutine runnable, so a paused node runs nothing inside its window and resumes exactly at its end. | TestContractNodePause<br>TestContractScheduledNodePause<br>TestContractNodeFaultDeterminism<br>TestContractNodePauseThenWedge |
| `hooks/runtime/rand.hook:28` | runtime.rand draws from the seeded stream; math/rand's global source consumes it. | TestContractMathRandSeed |
| `hooks/runtime/rand.hook:32` | maps_rand draws from the seeded stream, so map iteration order is reproducible. | TestContractMapSeed |
| `hooks/runtime/rand.hook:48` | bootstrapRand inside maps.AlgInit derives the map hash key from DSTSEED instead of host entropy, so map bucket placement is reproducible across processes. | TestContractMapHashCrossProcess |
| `hooks/runtime/rand.hook:36` | runtime.cheaprand draws from the seeded stream. | TestContractCheapRandSeed |
| `hooks/runtime/rand.hook:40` | runtime.cheaprandu64 draws from the seeded stream (go1.27 shape). | TestContractCheapRandSeed |
| `hooks/runtime/rand.hook:44` | runtime.cheaprand64 draws from the seeded stream (go<1.27 shape). | allowlisted: version-guarded off on go1.27.x; the go1.27 recipe at line 40 carries the same intent on this toolchain |
| `hooks/runtime/runtime2.hook:14` | Adds the per-g seed, simulated node index, priority and spawn-ordinal fields, per-site decision counters, identity slot, switch-delay counter, node-pause hold list and the transport wait mark to the g struct; the mark takes existing tail padding, so g's size is unchanged. | build-only |
| `hooks/runtime/runtime2.hook:62` | Mutex and RWMutex waits are idle in a synctest bubble, so the clock can advance while a goroutine waits for a lock; a goroutine held by a node.pause window is idle too, so a bubble whose only work is paused advances to the window's thaw instead of deadlocking. | TestContractMutexWaitIdle<br>TestContractSchedWaitReasons<br>TestContractNodePause<br>TestContractScheduledNodePause<br>TestContractNodeFaultDeterminism<br>TestContractNodePauseThenWedge |
| `hooks/runtime/runtime2.hook:72` | Declares the node-paused wait reason, the label a frozen goroutine carries in a wedge block and in synctest's idle test. | build-only |
| `hooks/runtime/runtime2.hook:78` | Names the node-paused wait reason "node paused" for the wedge block. | build-only |
| `hooks/runtime/select.hook:19` | select's case choice draws from the seeded stream. | TestContractSelectSeed |
| `hooks/runtime/select.hook:21` | An open select case's channel is adopted into the current bubble before idleness is computed; a case already closed before any bubble stays pre-bubble. | TestContractSelectAdoption<br>TestContractSelectClosedAdoption |
| `hooks/runtime/time.hook:13` | The timer heap's tie-break order draws from the seeded stream. | TestContractTimerOrder |
| `hooks/runtime/time.hook:15` | Adds the arming node to the runtime timer struct, so a fire can be attributed to the node that set the timer rather than to the unlabelled timer goroutine. | build-only |
| `hooks/runtime/time.hook:21` | Every timer arming (NewTimer, Reset, time.Sleep and a re-armed ticker) records the calling goroutine's simulated node on the timer. | TestContractSchedTimerFires<br>TestContractSchedBuckets |
| `hooks/runtime/time.hook:23` | A bubble timer that fires increments the goroutine ledger's timer count for the node that armed it, in the bucket of the fire; a host timer is not counted. | TestContractSchedTimerFires<br>TestContractSchedBuckets |
| `faulthooks/runtime/time.hook:14` | Sleep and timer deadlines are scaled by the active deadline fault. | TestContractFaultDeadlineScale |
| `faulthooks/runtime/time.hook:16` | A timer arming selected by the drop fault is pushed to maxWhen, deferring the deadline instead of hanging. | TestContractFaultTimerDrop |
| `faulthooks/runtime/time.hook:20` | time.Now reads the calling node's declared clock: a step moves only its wall reading, drift moves its wall and monotonic readings, and a node with no clock keeps the stock synctest reading. | TestContractNodeClockOffset<br>TestContractNodeClockStep<br>TestContractNodeClockDriftPersists<br>TestContractNodeClockDriftTimers<br>TestContractNodeClockWindowStats<br>TestContractNodeClockAcrossProcesses |
| `faulthooks/runtime/time.hook:30` | A timer, ticker or sleep armed on a drifting node has its deadline and period stretched by that node's rate, so a 1s timer on a 2000 permille node fires after 500ms of shared time. | TestContractNodeClockDriftTimers<br>TestContractNodeClockTimerArms<br>TestContractNodeClockTicker<br>TestContractNodeClockAcrossProcesses |
| `faulthooks/runtime/time.hook:32` | Reset re-arms a timer by the resetting node's drift, not by the rate in force when the timer was created. | TestContractNodeClockTimerReset |
| `hooks/runtime/time_nofake.hook:14` | nanotime reads the bubble clock, including runtime work on the system stack on behalf of a bubble goroutine. | TestContractBubbleTime |
| `faulthooks/internal/poll/fd_fsync_posix.hook:10` | FD.Fsync enters the durability site and deduplicates the underlying syscall charge, so one fsync is counted once. | allowlisted: reachable; no observable effect: on linux/amd64 os.File.Sync reaches syscall.Fsync, whose own recipe still applies the delay and counts the operation |
| `faulthooks/internal/poll/fd_unix.hook:10` | FD.Read applies the machine.io delay/fail action. | TestContractFaultIORead |
| `faulthooks/internal/poll/fd_unix.hook:15` | FD.Pread applies the machine.io delay/fail action. | TestContractFaultIOPread |
| `faulthooks/internal/poll/fd_unix.hook:20` | FD.Write applies the machine.io delay/fail action. | TestContractFaultIOWrite |
| `faulthooks/internal/poll/fd_unix.hook:25` | FD.Pwrite applies the machine.io delay/fail action. | TestContractFaultIOPwrite |
| `faulthooks/runtime/sema.hook:14` | A semaphore release selected by the lost-wake fault skips the wake, stranding a waiter. | TestContractFaultLostWake |
| `faulthooks/runtime/synctest.hook:14` | Initializes the fault base when a bubble starts, so window offsets are relative to bubble time. | allowlisted: reachable; no observable effect: the same base is initialized lazily by the first fault hook, so no deterministic probe distinguishes the two orders |
| `faulthooks/runtime/synctest.hook:16` | Every bubble clock advance goes through the fault transform, applying clock scale and clock skew. | TestContractFaultClockScale<br>TestContractFaultSkew<br>TestContractCPUClockFaultClock |
| `faulthooks/syscall/syscall_linux.hook:12` | Syscall counts and prices file traps crossing the raw syscall funnel. | TestContractFaultTrapSyscall |
| `faulthooks/syscall/syscall_linux.hook:15` | Syscall6 counts and prices file traps crossing the raw syscall funnel. | TestContractFaultTrapSyscall6 |
| `faulthooks/syscall/zsyscall_linux_amd64.hook:11` | Fdatasync enters the durability site directly, so stores that bypass package os still see fsync faults. | TestContractFaultRawFsync |
| `faulthooks/syscall/zsyscall_linux_amd64.hook:16` | Fsync enters the durability site directly, so stores that bypass package os still see fsync faults. | TestContractFaultRawFsync |
| `hooks/syscall/syscall_linux.hook:12` | RawSyscall6 is the one raw-syscall funnel on linux/amd64: virtualised traps answer from the bubble clock and the node, unknown traps are counted by number, and every other path stays stock. | TestContractSyscallClockGettime<br>TestContractSyscallTime<br>TestContractSyscallGetrandom<br>TestContractSyscallUname<br>TestContractSyscallRawIdentity<br>TestContractSyscallUnknownReport<br>TestContractSyscallIdentityCrossProcess<br>TestContractSyscallStockOutsideBubble |
| `hooks/syscall/syscall_linux_amd64.hook:7` | Gettimeofday, which reaches the kernel through assembly on linux/amd64, returns the bubble clock instead of the host's. | TestContractSyscallGettimeofday |
| `hooks/syscall/syscall_linux_amd64.hook:12` | syscall.Time returns bubble seconds, matching the raw SYS_TIME path. | TestContractSyscallTime |
| `hooks/syscall/zsyscall_linux_amd64.hook:8` | Getpid, which uses the rawSyscallNoError assembly path, returns 1000+node index or the node's override. | TestContractSyscallGetpid<br>TestContractSyscallIdentityCrossProcess<br>TestContractSyscallStockOutsideBubble |
| `hooks/syscall/zsyscall_linux_amd64.hook:13` | Getppid returns the node's declared parent id, default 1000. | TestContractSyscallGetppid<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/zsyscall_linux_amd64.hook:18` | Gettid returns the node's declared thread id, default 1000. | TestContractSyscallGettid<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/zsyscall_linux_amd64.hook:23` | Getuid returns the node's declared uid, default 1000. | TestContractSyscallGetuid<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/zsyscall_linux_amd64.hook:28` | Geteuid returns the node's declared effective uid, default 1000. | TestContractSyscallGeteuid<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/zsyscall_linux_amd64.hook:33` | Getgid returns the node's declared gid, default 1000. | TestContractSyscallGetgid<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/zsyscall_linux_amd64.hook:38` | Getegid returns the node's declared effective gid, default 1000. | TestContractSyscallGetegid<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/env_unix.hook:11` | Inside a bubble Getenv reads the calling goroutine's node environment and never the host's. | TestContractSyscallEnvIsolation<br>TestContractSyscallIdentityCrossProcess<br>TestContractSyscallStockOutsideBubble |
| `hooks/syscall/env_unix.hook:16` | Inside a bubble Setenv writes the calling goroutine's node environment, with the stock validation, and never calls runtimeSetenv on the host. | TestContractSyscallEnvIsolation |
| `hooks/syscall/env_unix.hook:24` | Inside a bubble Unsetenv removes a variable from the calling goroutine's node environment only. | TestContractSyscallEnvIsolation |
| `hooks/syscall/env_unix.hook:29` | Inside a bubble Environ returns the node's declared environment in sorted order, not the host's process environment. | TestContractSyscallEnvIsolation<br>TestContractSyscallIdentityCrossProcess |
| `hooks/syscall/env_unix.hook:34` | Inside a bubble Clearenv empties only the calling goroutine's node environment; the host environment and other nodes keep their variables. | TestContractSyscallEnvClear |
| `hooks/os/file.hook:16` | In a bubble with a vfs interposer, OpenFile on a path under a node's mount opens the file on that mount (a descriptor on its kernel object), refuses another node's mount with vfs.ErrOtherNode, counts a path under no mount as a bypass, and answers the synthetic /proc view (self identity, cpuinfo, meminfo, diskstats) or denies and counts every other /proc path. | TestContractVFSOpen<br>TestContractVFSOtherNode<br>TestContractVFSDroppedFsync<br>TestContractVFSTornWrite<br>TestContractVFSENOSPC<br>TestContractVFSDiskFaultAccount<br>TestContractFileCostKeysMountedPathsLogically<br>TestContractFileCostFsyncChargesVirtualTime<br>TestContractProcSelfIdentity<br>TestContractProcUnknownCounted<br>TestContractProcFDListing<br>TestContractProcCPUInfoMemInfo<br>TestContractProcDiskStats<br>TestContractVFSLogicalStatfs |
| `hooks/os/file.hook:20` | Mkdir (and MkdirAll and MkdirTemp through it) creates the directory on the node's mount, durable once its parent is fsynced. | TestContractVFSMkdir<br>TestContractVFSDirSync |
| `hooks/os/file.hook:34` | os.ReadDir routes through the interposer's open, so /proc/self/fd is the node's synthetic descriptor listing and a mount directory is read from its mirror. | TestContractProcFDListing |
| `hooks/os/dir.hook:10` | Readdirnames on a descriptor the interposer opened for a synthetic /proc directory returns the node's current VFS descriptor names from memory, without host getdents. | TestContractProcFDListing |
| `hooks/os/dir.hook:25` | ReadDir on a descriptor the interposer opened for a synthetic /proc directory returns the node's current VFS descriptor names as directory entries from memory, without host getdents. | TestContractProcFDListing |
| `hooks/os/file.hook:27` | Rename moves a file or directory on the node's mount, durable once both parents are fsynced. | TestContractVFSRename |
| `hooks/os/file_posix.hook:5` | Chtimes sets the modification time the node's mount reports. | TestContractVFSStatAcrossProcesses |
| `hooks/os/file_unix.hook:12` | readlink routes a synthetic /proc link: /proc/self/exe (and /proc/<the node's simulated pid>/exe) is the node's stable executable path, /proc/self/fd/<n> is the logical target of a VFS descriptor, and every other /proc link is denied and counted. A name on a node's mount is EINVAL, since the mount keeps no links. A host link keeps the stock syscall. | TestContractProcExeIdentity<br>TestContractVFSPathCalls |
| `hooks/os/file_unix.hook:5` | Remove unlinks a file or empty directory on the node's mount. | TestContractVFSRemove |
| `hooks/os/path.hook:5` | RemoveAll removes a tree on the node's mount. | TestContractVFSRemoveAll |
| `hooks/os/stat.hook:5` | Stat on a mounted path reports the virtual size and the bubble time of the last write, identically in every process; another node's path is refused, and a synthetic /proc or executable path answers with the same regular file a stat of its target reports. | TestContractVFSStatAcrossProcesses<br>TestContractVFSOtherNode<br>TestContractProcSelfIdentity<br>TestContractProcUnknownCounted<br>TestContractProcExeIdentity<br>TestContractProcCPUInfoMemInfo<br>TestContractProcDiskStats |
| `hooks/os/stat.hook:9` | Lstat on a mounted path reports the file, not the scratch mirror's symlink, with the virtual size and mtime; /proc/self/exe lstat is a symlink. | TestContractVFSStatAcrossProcesses<br>TestContractProcSelfIdentity<br>TestContractProcExeIdentity |
| `hooks/internal/poll/fd_posix.hook:4` | Ftruncate on a mounted descriptor journals the removed tail, so a crash before the next sync restores it. | TestContractVFSTruncateJournal |
| `hooks/internal/poll/fd_unix.hook:13` | Write on a mounted descriptor journals the bytes it overwrites, applies a torn-write or ENOSPC fault, so a crash before the next sync restores them. | TestContractVFSWriteJournal<br>TestContractVFSDroppedFsync<br>TestContractVFSTornWrite<br>TestContractVFSENOSPC<br>TestContractVFSDiskFaultAccount<br>TestContractFileCostKeysMountedPathsLogically<br>TestContractFileCostFsyncChargesVirtualTime |
| `hooks/internal/poll/fd_unix.hook:17` | Pwrite on a mounted descriptor journals the bytes it overwrites, so a crash before the next sync restores them. | TestContractVFSPwriteJournal |
| `hooks/internal/poll/fd_unix.hook:21` | Fstat ((*os.File).Stat) on a mounted descriptor reports the mount's size, mode and mtime. | TestContractVFSStatAcrossProcesses |
| `hooks/internal/poll/fd_unix.hook:25` | Closing a mounted descriptor forgets it before its number can be reused, so a later host file on that number is not routed. | TestContractVFSClose |
| `hooks/syscall/zsyscall_linux_amd64.hook:43` | Fdatasync on a mounted descriptor commits the file's data in the mount, so a crash keeps it. | TestContractVFSFdatasync |
| `hooks/syscall/zsyscall_linux_amd64.hook:50` | Fsync (os.File.Sync) on a mounted descriptor commits the file's data, or a directory's entries, in the mount, so a crash keeps them and loses what was never synced; a lost-fsync fault returns success without committing. | TestContractVFSFsync<br>TestContractVFSDirSync<br>TestContractVFSDroppedFsync<br>TestContractVFSTornWrite<br>TestContractVFSDiskFaultAccount<br>TestContractFileCostKeysMountedPathsLogically<br>TestContractFileCostFsyncChargesVirtualTime |
| `hooks/syscall/zsyscall_linux_amd64.hook:57` | Statfs on a path under a node's mount answers with the mount's fixed file system (ext4 magic, 128 GiB of 4096-byte blocks, 8Mi inodes), its free space and inodes following the mount's contents; a disk made with vfs.NewAtLogical answers at its logical name, which does not exist on the host, and a host path keeps the kernel's answer. | TestContractVFSLogicalStatfs |
| `hooks/syscall/zsyscall_linux_amd64.hook:64` | Chdir (os.Chdir) to a path under a node's mount is refused with EPERM and counted in the interposer's refusals: the process's working directory cannot move to a logical name the host does not have. | TestContractVFSPathCalls |
| `hooks/syscall/zsyscall_linux_amd64.hook:70` | Fstatfs on a descriptor the interposer opened answers with its mount's fixed file system, the same answer as Statfs on its path, instead of the kernel object's (a memfd's tmpfs). | TestContractVFSLogicalStatfs |
| `hooks/syscall/zsyscall_linux_amd64.hook:77` | Truncate (os.Truncate) on a path under a node's mount cuts the mount's file, journaled like a descriptor's truncate; a directory is EISDIR. | TestContractVFSPathCalls |
| `hooks/syscall/syscall_linux.hook:17` | Access on a path under a node's mount answers from the mount's own owner permission bits, and ENOENT for a missing name, instead of reaching the host. | TestContractVFSPathCalls |
| `hooks/syscall/syscall_linux.hook:23` | Chmod (os.Chmod) on a path under a node's mount sets the mode the mount reports. | TestContractVFSPathCalls |
| `hooks/syscall/syscall_linux.hook:29` | Chown (os.Chown) on a path under a node's mount is refused with EPERM and counted: the mount keeps no owners. | TestContractVFSPathCalls |
| `hooks/syscall/syscall_linux.hook:35` | Link (os.Link) with a name on a node's mount is refused with EPERM and counted, and EXDEV between a host path and the mount: the mount keeps no hard links. | TestContractVFSPathCalls |
| `hooks/syscall/syscall_linux.hook:41` | Symlink (os.Symlink) creating a name on a node's mount is refused with EPERM and counted: the mount keeps no symlinks. | TestContractVFSPathCalls |
| `hooks/syscall/syscall_linux_amd64.hook:17` | Lchown (os.Lchown) on a path under a node's mount is refused with EPERM and counted: the mount keeps no owners. | TestContractVFSPathCalls |
| `hooks/runtime/vgetrandom_linux.hook:12` | Inside a bubble runtime.vgetrandom reports the vDSO unsupported, so golang.org/x/sys/unix and internal/syscall/unix fall back to Syscall(getrandom), which the funnel fills from the calling node's seed. | TestContractXSysGetrandom |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:10` | unix.Getegid calls package syscall's virtualised Getegid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:21` | unix.Geteuid calls package syscall's virtualised Geteuid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:32` | unix.Getgid calls package syscall's virtualised Getgid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:43` | unix.Getuid calls package syscall's virtualised Getuid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:54` | unix.Statfs calls package syscall's Statfs, so a path under a node's mount answers with the mount's file system instead of reaching the host. | TestContractVFSLogicalStatfs |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:75` | unix.Fstatfs calls package syscall's Fstatfs, so a descriptor on a node's mount answers with the mount's file system instead of its kernel object's. | TestContractVFSLogicalStatfs |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:11` | unix.Getpid calls package syscall's virtualised Getpid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:22` | unix.Getppid calls package syscall's virtualised Getppid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:33` | unix.Gettid calls package syscall's virtualised Gettid instead of x/sys's RawSyscallNoError assembly bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:44` | unix.Getresuid reaches Syscall(SYS_GETRESUID), whose GOROOT funnel writes the node's real/effective/saved user ids, instead of the RawSyscallNoError bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:55` | unix.Getresgid reaches Syscall(SYS_GETRESGID), whose GOROOT funnel writes the node's real/effective/saved group ids, instead of the RawSyscallNoError bypass. | TestContractXSysIdentity |
| `modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:11` | unix.Gettimeofday calls dstGettimeofday, which reaches the patched RawSyscall6 funnel, instead of x/sys's asm gettimeofday and the runtime VDSO symbol. | TestContractXSysClock |
| `modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:24` | unix.Time calls dstTime, which reaches the patched RawSyscall6 funnel, instead of x/sys's asm gettimeofday and the runtime VDSO symbol. | TestContractXSysClock |
| `modulehooks/x-sys@v0.47.0/unix/syscall_linux.hook:8` | Declares dstGettimeofday and dstTime, the funnel-routed helpers the amd64 clock wrappers call; omitting it makes them undefined. | build-only |

## Contracts

| Contract | Recipes |
| --- | --- |
| `TestContractAutoGC` | `hooks/runtime/malloc.hook:11`<br>`hooks/runtime/mgc.hook:14`<br>`hooks/runtime/mgc.hook:20`<br>`hooks/runtime/mgc.hook:25` |
| `TestContractBubbleTime` | `hooks/runtime/time_nofake.hook:14` |
| `TestContractCPUClockAcrossProcesses` | `hooks/runtime/synctest.hook:23` |
| `TestContractCPUClockFaultClock` | `faulthooks/runtime/synctest.hook:16`<br>`hooks/runtime/synctest.hook:23` |
| `TestContractCPUClockOffNeutral` | `hooks/runtime/synctest.hook:23` |
| `TestContractCPUClockRecord` | `hooks/runtime/synctest.hook:23` |
| `TestContractCPUClockWake` | `hooks/runtime/synctest.hook:23` |
| `TestContractCPUCountsTimesRates` | `hooks/runtime/proc.hook:149` |
| `TestContractCPUMaxRunnable` | `hooks/runtime/proc.hook:131`<br>`hooks/runtime/proc.hook:151` |
| `TestContractCPURecord` | `hooks/runtime/proc.hook:131`<br>`hooks/runtime/proc.hook:149` |
| `TestContractCPUZeroRatesNeutral` | `hooks/runtime/proc.hook:149` |
| `TestContractChanAdoption` | `hooks/runtime/chan.hook:20` |
| `TestContractChanClosedAdoption` | `hooks/runtime/chan.hook:20` |
| `TestContractCheapRandSeed` | `hooks/runtime/rand.hook:36`<br>`hooks/runtime/rand.hook:40` |
| `TestContractClockEscapes` | `hooks/runtime/proc.hook:45` |
| `TestContractCryptoRandSeed` | `hooks/crypto/internal/sysrand/rand.hook:28` |
| `TestContractFaultClockScale` | `faulthooks/runtime/synctest.hook:16` |
| `TestContractFaultDeadlineScale` | `faulthooks/runtime/time.hook:14` |
| `TestContractFaultIOPread` | `faulthooks/internal/poll/fd_unix.hook:15` |
| `TestContractFaultIOPwrite` | `faulthooks/internal/poll/fd_unix.hook:25` |
| `TestContractFaultIORead` | `faulthooks/internal/poll/fd_unix.hook:10` |
| `TestContractFaultIOWrite` | `faulthooks/internal/poll/fd_unix.hook:20` |
| `TestContractFaultLostWake` | `faulthooks/runtime/sema.hook:14` |
| `TestContractFaultRawFsync` | `faulthooks/syscall/zsyscall_linux_amd64.hook:11`<br>`faulthooks/syscall/zsyscall_linux_amd64.hook:16` |
| `TestContractFaultSeedCollapse` | `faulthooks/math/rand/rand.hook:19` |
| `TestContractFaultSkew` | `faulthooks/runtime/synctest.hook:16` |
| `TestContractFaultStrand` | `faulthooks/runtime/proc.hook:14` |
| `TestContractFaultTimerDrop` | `faulthooks/runtime/time.hook:16` |
| `TestContractFaultTrapSyscall` | `faulthooks/syscall/syscall_linux.hook:12` |
| `TestContractFaultTrapSyscall6` | `faulthooks/syscall/syscall_linux.hook:15` |
| `TestContractFeatureGates` | `hooks/runtime/proc.hook:18` |
| `TestContractFileCostFsyncChargesVirtualTime` | `hooks/internal/poll/fd_unix.hook:13`<br>`hooks/os/file.hook:16`<br>`hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractFileCostKeysMountedPathsLogically` | `hooks/internal/poll/fd_unix.hook:13`<br>`hooks/os/file.hook:16`<br>`hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractGCSuppressed` | `hooks/runtime/mgc.hook:14` |
| `TestContractHeapAddressDeterminism` | `hooks/runtime/malloc.hook:9` |
| `TestContractIdentityLeak` | `hooks/runtime/proc.hook:14`<br>`hooks/runtime/proc.hook:43`<br>`hooks/runtime/proc.hook:47` |
| `TestContractLockAccounting` | `hooks/internal/sync/mutex.hook:45`<br>`hooks/internal/sync/mutex.hook:50`<br>`hooks/internal/sync/mutex.hook:52` |
| `TestContractMapHashCrossProcess` | `hooks/runtime/proc.hook:122`<br>`hooks/runtime/proc.hook:127`<br>`hooks/runtime/rand.hook:48` |
| `TestContractMapSeed` | `hooks/runtime/rand.hook:32` |
| `TestContractMathRandSeed` | `hooks/math/rand/rand.hook:20`<br>`hooks/runtime/rand.hook:28` |
| `TestContractMutexProfileOff` | `hooks/runtime/lock_spinbit.hook:14` |
| `TestContractMutexWaitIdle` | `hooks/runtime/runtime2.hook:62` |
| `TestContractNetDialConcurrent` | `hooks/net/dial.hook:19` |
| `TestContractNetDialRoutes` | `hooks/net/dial.hook:19` |
| `TestContractNetListenRoutes` | `hooks/net/dial.hook:23` |
| `TestContractNetNeutral` | `hooks/net/dial.hook:19`<br>`hooks/net/dial.hook:23` |
| `TestContractNodeClockAcrossProcesses` | `faulthooks/runtime/time.hook:20`<br>`faulthooks/runtime/time.hook:30` |
| `TestContractNodeClockDriftPersists` | `faulthooks/runtime/time.hook:20` |
| `TestContractNodeClockDriftTimers` | `faulthooks/runtime/time.hook:20`<br>`faulthooks/runtime/time.hook:30` |
| `TestContractNodeClockOffset` | `faulthooks/runtime/time.hook:20` |
| `TestContractNodeClockStep` | `faulthooks/runtime/time.hook:20` |
| `TestContractNodeClockTicker` | `faulthooks/runtime/time.hook:30` |
| `TestContractNodeClockTimerArms` | `faulthooks/runtime/time.hook:30` |
| `TestContractNodeClockTimerReset` | `faulthooks/runtime/time.hook:32` |
| `TestContractNodeClockWindowStats` | `faulthooks/runtime/time.hook:20` |
| `TestContractNodeFaultDeterminism` | `faulthooks/runtime/proc.hook:19`<br>`hooks/runtime/proc.hook:131`<br>`hooks/runtime/runtime2.hook:62` |
| `TestContractNodeHostname` | `hooks/os/sys.hook:6` |
| `TestContractNodeIdentityAcrossProcesses` | `hooks/os/sys.hook:6`<br>`hooks/os/user/lookup.hook:7`<br>`hooks/runtime/debug.hook:6`<br>`hooks/time/zoneinfo.hook:7` |
| `TestContractNodeInheritance` | `hooks/runtime/proc.hook:131` |
| `TestContractNodeNumCPU` | `hooks/runtime/debug.hook:6` |
| `TestContractNodePause` | `faulthooks/runtime/proc.hook:19`<br>`hooks/runtime/runtime2.hook:62` |
| `TestContractNodePauseThenWedge` | `faulthooks/runtime/proc.hook:19`<br>`hooks/runtime/runtime2.hook:62` |
| `TestContractNodeSiblings` | `hooks/runtime/proc.hook:131` |
| `TestContractNodeTimeLocal` | `hooks/time/zoneinfo.hook:7` |
| `TestContractNodeUnlabelled` | `hooks/runtime/proc.hook:131` |
| `TestContractNodeUser` | `hooks/os/user/lookup.hook:7` |
| `TestContractPointerIdentityOverflow` | `hooks/internal/runtime/maps/map.hook:2`<br>`hooks/internal/runtime/maps/map.hook:4`<br>`hooks/internal/runtime/maps/runtime.hook:2`<br>`hooks/internal/runtime/maps/runtime_fast64.hook:10`<br>`hooks/internal/runtime/maps/runtime_fast64.hook:2`<br>`hooks/internal/runtime/maps/table.hook:2`<br>`hooks/internal/runtime/maps/table.hook:4`<br>`hooks/runtime/alg.hook:2` |
| `TestContractPointerMapHashCrossProcess` | `hooks/internal/runtime/maps/map.hook:2`<br>`hooks/internal/runtime/maps/map.hook:4`<br>`hooks/internal/runtime/maps/runtime.hook:2`<br>`hooks/internal/runtime/maps/runtime_fast64.hook:10`<br>`hooks/internal/runtime/maps/runtime_fast64.hook:2`<br>`hooks/internal/runtime/maps/table.hook:2`<br>`hooks/internal/runtime/maps/table.hook:4`<br>`hooks/runtime/alg.hook:2` |
| `TestContractProcCPUInfoMemInfo` | `hooks/os/file.hook:16`<br>`hooks/os/stat.hook:5` |
| `TestContractProcDiskStats` | `hooks/os/file.hook:16`<br>`hooks/os/stat.hook:5` |
| `TestContractProcExeIdentity` | `hooks/os/file_unix.hook:12`<br>`hooks/os/stat.hook:5`<br>`hooks/os/stat.hook:9` |
| `TestContractProcFDListing` | `hooks/os/dir.hook:10`<br>`hooks/os/dir.hook:25`<br>`hooks/os/file.hook:16`<br>`hooks/os/file.hook:34` |
| `TestContractProcSelfIdentity` | `hooks/os/file.hook:16`<br>`hooks/os/stat.hook:5`<br>`hooks/os/stat.hook:9` |
| `TestContractProcUnknownCounted` | `hooks/os/file.hook:16`<br>`hooks/os/stat.hook:5` |
| `TestContractRunQueueShuffle` | `hooks/runtime/proc.hook:104`<br>`hooks/runtime/proc.hook:110`<br>`hooks/runtime/proc.hook:116`<br>`hooks/runtime/proc.hook:98` |
| `TestContractSchedBuckets` | `hooks/runtime/proc.hook:151`<br>`hooks/runtime/time.hook:21`<br>`hooks/runtime/time.hook:23` |
| `TestContractSchedForcedOneP` | `hooks/runtime/proc.hook:133` |
| `TestContractSchedLIFO` | `hooks/runtime/proc.hook:70` |
| `TestContractSchedPCT` | `hooks/runtime/proc.hook:135`<br>`hooks/runtime/proc.hook:137`<br>`hooks/runtime/proc.hook:153`<br>`hooks/runtime/proc.hook:155`<br>`hooks/runtime/proc.hook:18`<br>`hooks/runtime/proc.hook:70` |
| `TestContractSchedPCTGlobal` | `hooks/runtime/proc.hook:157` |
| `TestContractSchedPCTInvalid` | `hooks/runtime/proc.hook:18` |
| `TestContractSchedPolicies` | `hooks/runtime/proc.hook:18`<br>`hooks/runtime/proc.hook:70` |
| `TestContractSchedPriority` | `hooks/runtime/proc.hook:135`<br>`hooks/runtime/proc.hook:137`<br>`hooks/runtime/proc.hook:70` |
| `TestContractSchedRandPrio` | `hooks/runtime/proc.hook:135`<br>`hooks/runtime/proc.hook:137`<br>`hooks/runtime/proc.hook:18`<br>`hooks/runtime/proc.hook:70` |
| `TestContractSchedRunnableMax` | `hooks/runtime/proc.hook:131`<br>`hooks/runtime/proc.hook:151` |
| `TestContractSchedTimerFires` | `hooks/runtime/time.hook:21`<br>`hooks/runtime/time.hook:23` |
| `TestContractSchedWaitReasons` | `hooks/runtime/proc.hook:151`<br>`hooks/runtime/runtime2.hook:62` |
| `TestContractScheduledNodeCrashHost` | `hooks/runtime/proc.hook:131` |
| `TestContractScheduledNodeCrashProcess` | `hooks/runtime/proc.hook:131` |
| `TestContractScheduledNodePause` | `faulthooks/runtime/proc.hook:19`<br>`hooks/runtime/runtime2.hook:62` |
| `TestContractSeedEnv` | `hooks/runtime/proc.hook:18` |
| `TestContractSelectAdoption` | `hooks/runtime/select.hook:21` |
| `TestContractSelectClosedAdoption` | `hooks/runtime/select.hook:21` |
| `TestContractSelectSeed` | `hooks/runtime/select.hook:19` |
| `TestContractSwitchDelay` | `hooks/runtime/proc.hook:14`<br>`hooks/runtime/proc.hook:18` |
| `TestContractSyscallClockGettime` | `hooks/syscall/syscall_linux.hook:12` |
| `TestContractSyscallEnvClear` | `hooks/syscall/env_unix.hook:34` |
| `TestContractSyscallEnvIsolation` | `hooks/syscall/env_unix.hook:11`<br>`hooks/syscall/env_unix.hook:16`<br>`hooks/syscall/env_unix.hook:24`<br>`hooks/syscall/env_unix.hook:29` |
| `TestContractSyscallGetegid` | `hooks/syscall/zsyscall_linux_amd64.hook:38` |
| `TestContractSyscallGeteuid` | `hooks/syscall/zsyscall_linux_amd64.hook:28` |
| `TestContractSyscallGetgid` | `hooks/syscall/zsyscall_linux_amd64.hook:33` |
| `TestContractSyscallGetpid` | `hooks/syscall/zsyscall_linux_amd64.hook:8` |
| `TestContractSyscallGetppid` | `hooks/syscall/zsyscall_linux_amd64.hook:13` |
| `TestContractSyscallGetrandom` | `hooks/syscall/syscall_linux.hook:12` |
| `TestContractSyscallGettid` | `hooks/syscall/zsyscall_linux_amd64.hook:18` |
| `TestContractSyscallGettimeofday` | `hooks/syscall/syscall_linux_amd64.hook:7` |
| `TestContractSyscallGetuid` | `hooks/syscall/zsyscall_linux_amd64.hook:23` |
| `TestContractSyscallIdentityCrossProcess` | `hooks/syscall/env_unix.hook:11`<br>`hooks/syscall/env_unix.hook:29`<br>`hooks/syscall/syscall_linux.hook:12`<br>`hooks/syscall/zsyscall_linux_amd64.hook:13`<br>`hooks/syscall/zsyscall_linux_amd64.hook:18`<br>`hooks/syscall/zsyscall_linux_amd64.hook:23`<br>`hooks/syscall/zsyscall_linux_amd64.hook:28`<br>`hooks/syscall/zsyscall_linux_amd64.hook:33`<br>`hooks/syscall/zsyscall_linux_amd64.hook:38`<br>`hooks/syscall/zsyscall_linux_amd64.hook:8` |
| `TestContractSyscallRawIdentity` | `hooks/syscall/syscall_linux.hook:12` |
| `TestContractSyscallStockOutsideBubble` | `hooks/syscall/env_unix.hook:11`<br>`hooks/syscall/syscall_linux.hook:12`<br>`hooks/syscall/zsyscall_linux_amd64.hook:8` |
| `TestContractSyscallTime` | `hooks/syscall/syscall_linux.hook:12`<br>`hooks/syscall/syscall_linux_amd64.hook:12` |
| `TestContractSyscallUname` | `hooks/syscall/syscall_linux.hook:12` |
| `TestContractSyscallUnknownReport` | `hooks/syscall/syscall_linux.hook:12` |
| `TestContractSysmonOff` | `hooks/runtime/proc.hook:55` |
| `TestContractTimerOrder` | `hooks/runtime/time.hook:13` |
| `TestContractTraceEvents` | `hooks/runtime/proc.hook:14`<br>`hooks/runtime/proc.hook:35`<br>`hooks/runtime/proc.hook:53` |
| `TestContractVFSClose` | `hooks/internal/poll/fd_unix.hook:25` |
| `TestContractVFSDirSync` | `hooks/os/file.hook:20`<br>`hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractVFSDiskFaultAccount` | `hooks/internal/poll/fd_unix.hook:13`<br>`hooks/os/file.hook:16`<br>`hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractVFSDroppedFsync` | `hooks/internal/poll/fd_unix.hook:13`<br>`hooks/os/file.hook:16`<br>`hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractVFSENOSPC` | `hooks/internal/poll/fd_unix.hook:13`<br>`hooks/os/file.hook:16` |
| `TestContractVFSFdatasync` | `hooks/syscall/zsyscall_linux_amd64.hook:43` |
| `TestContractVFSFsync` | `hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractVFSLogicalStatfs` | `hooks/os/file.hook:16`<br>`hooks/syscall/zsyscall_linux_amd64.hook:57`<br>`hooks/syscall/zsyscall_linux_amd64.hook:70`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:54`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:75` |
| `TestContractVFSMkdir` | `hooks/os/file.hook:20` |
| `TestContractVFSOpen` | `hooks/os/file.hook:16` |
| `TestContractVFSOtherNode` | `hooks/os/file.hook:16`<br>`hooks/os/stat.hook:5` |
| `TestContractVFSPathCalls` | `hooks/os/file_unix.hook:12`<br>`hooks/syscall/syscall_linux.hook:17`<br>`hooks/syscall/syscall_linux.hook:23`<br>`hooks/syscall/syscall_linux.hook:29`<br>`hooks/syscall/syscall_linux.hook:35`<br>`hooks/syscall/syscall_linux.hook:41`<br>`hooks/syscall/syscall_linux_amd64.hook:17`<br>`hooks/syscall/zsyscall_linux_amd64.hook:64`<br>`hooks/syscall/zsyscall_linux_amd64.hook:77` |
| `TestContractVFSPwriteJournal` | `hooks/internal/poll/fd_unix.hook:17` |
| `TestContractVFSRemove` | `hooks/os/file_unix.hook:5` |
| `TestContractVFSRemoveAll` | `hooks/os/path.hook:5` |
| `TestContractVFSRename` | `hooks/os/file.hook:27` |
| `TestContractVFSStatAcrossProcesses` | `hooks/internal/poll/fd_unix.hook:21`<br>`hooks/os/file_posix.hook:5`<br>`hooks/os/stat.hook:5`<br>`hooks/os/stat.hook:9` |
| `TestContractVFSTornWrite` | `hooks/internal/poll/fd_unix.hook:13`<br>`hooks/os/file.hook:16`<br>`hooks/syscall/zsyscall_linux_amd64.hook:50` |
| `TestContractVFSTruncateJournal` | `hooks/internal/poll/fd_posix.hook:4` |
| `TestContractVFSWriteJournal` | `hooks/internal/poll/fd_unix.hook:13` |
| `TestContractWedgeBudget` | `hooks/runtime/proc.hook:151`<br>`hooks/runtime/proc.hook:47` |
| `TestContractWedgeChannel` | `hooks/runtime/proc.hook:14`<br>`hooks/runtime/proc.hook:47`<br>`hooks/runtime/synctest.hook:26` |
| `TestContractWedgeHealthy` | `hooks/runtime/synctest.hook:26` |
| `TestContractWedgeLockCycle` | `hooks/runtime/proc.hook:14`<br>`hooks/runtime/proc.hook:47`<br>`hooks/runtime/synctest.hook:26` |
| `TestContractXSysClock` | `modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:11`<br>`modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:24` |
| `TestContractXSysGetrandom` | `hooks/runtime/vgetrandom_linux.hook:12` |
| `TestContractXSysIdentity` | `modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:11`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:22`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:33`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:44`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:55`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:10`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:21`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:32`<br>`modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:43` |
