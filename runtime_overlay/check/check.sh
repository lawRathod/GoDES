#!/usr/bin/env bash
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SEAM="$(cd "$HERE/.." && pwd)"
CHECK="$HERE"
BUILD="${CHECK_BUILD:-$HERE/build}"
RUNS="${RUNS:-5}"
FAIL=0
mkdir -p "$BUILD"

export GOTOOLCHAIN=local
# The seam assumes one P, from process start: setGOMAXPROCS inside a test is not
# enough, because startup goroutines run on the default Ps before the test body.
export GOMAXPROCS=1
# Remove wall-clock-driven preemption so the only order decisions left are the
# ones the patch controls.
export GODEBUG=asyncpreemptoff=1

echo "== generating overlay =="
python3 "$SEAM/mkpatch.py" >/dev/null || { echo "FATAL: mkpatch.py failed"; exit 1; }
if gofmt -l "$SEAM/patch" | grep -q .; then
	echo "  FAIL generated tree is not gofmt-clean:"
	gofmt -l "$SEAM/patch" | sed "s|^|       |"
	FAIL=1
else
	echo "  ok   generated GOROOT tree is gofmt-clean"
fi
OVERLAY="$SEAM/patch/overlay.json"

echo "== building =="
( cd "$CHECK" && go test -c -o "$BUILD/stock.test" . ) || exit 1
echo "  stock.test    stock toolchain"
( cd "$CHECK" && go test -c -tags dstseed,faultcheck,dstfault -overlay="$OVERLAY" -o "$BUILD/patched.test" . ) || exit 1
echo "  patched.test  overlay + -tags dstseed,faultcheck,dstfault"

NOFAULTS="$BUILD/_nofaults"
mkdir -p "$NOFAULTS"
python3 "$SEAM/mkpatch.py" --no-faults -o "$NOFAULTS" >/dev/null || { echo "FATAL: mkpatch.py --no-faults failed"; exit 1; }
( cd "$CHECK" && go test -c -tags dstseed -overlay="$NOFAULTS/overlay.json" -o "$BUILD/nofaults.test" . ) || exit 1
echo "  nofaults.test overlay generated --no-faults (neutrality baseline)"

if grep -rl 'dstFault' "$NOFAULTS" | grep -q .; then
	echo "  FAIL --no-faults tree still carries fault code (stale generation):"
	grep -rl 'dstFault' "$NOFAULTS" | sed 's|^|       |'
	FAIL=1
else
	echo "  ok   --no-faults tree carries no fault code"
fi

# uniq_sigs <binary> <test> <seed> -> number of distinct SELECT/ORDER signatures
uniq_sigs() {
	local bin="$1" test="$2" seed="$3"
	local i
	for i in $(seq "$RUNS"); do
		DSTSEED="$seed" "$bin" -test.run "^$test\$" 2>&1 |
			awk '$1=="RESEED" {print $4, $5}'
	done | sort -u | wc -l | tr -d ' '
}

# sig_at <binary> <test> <seed> -> the single signature, or "" if unstable
sig_at() {
	local bin="$1" test="$2" seed="$3"
	uniq_sigs "$bin" "$test" "$seed"
}

assert_eq() { # assert_eq <want> <got> <label>
	if [ "$2" != "$1" ]; then
		echo "  FAIL $3: want $1, got $2"
		FAIL=1
	else
		echo "  ok   $3 ($2)"
	fi
}

echo
echo "== seam-on determinism =="
n42=$(uniq_sigs "$BUILD/patched.test" TestSeededScheduling 42)
assert_eq 1 "$n42" "patched, seed 42, $RUNS processes -> one signature"

echo "== seam makes a difference =="
nstock=$(uniq_sigs "$BUILD/stock.test" TestSeededScheduling "")
if [ "$nstock" -lt 2 ] && [ "$RUNS" -ge 2 ]; then
	echo "  WARN stock, no seed: $RUNS processes gave one signature (expected several)"
else
	echo "  ok   stock, no seed: $nstock distinct signatures in $RUNS processes"
fi

boot_sig() {
	local bin="$1"
	shift
	env "$@" "$bin" -test.run '^TestSeededSchedulingBootOnly$' 2>&1 |
		awk '$1=="BOOT"{print $4, $5}'
}

boot_sigs() { # distinct BOOT signatures over $RUNS processes
	local i
	for i in $(seq "$RUNS"); do boot_sig "$@"; done | sort -u | wc -l | tr -d ' '
}

noff=$(uniq_sigs "$BUILD/patched.test" TestSeededScheduling 0)
if [ "$noff" -lt 2 ] && [ "$RUNS" -ge 2 ]; then
	echo "  WARN patched, DSTSEED=0 (seam off): $noff signature(s)"
else
	echo "  ok   patched, DSTSEED=0 (explicit seam off): $noff distinct signatures"
fi

echo "== the seam is ON by default =="
assert_eq "$(boot_sig "$BUILD/patched.test" DSTSEED=42)" \
	"$(boot_sig "$BUILD/patched.test" -u DSTSEED)" \
	"unset DSTSEED == DSTSEED=42 (the default is seed 42)"
assert_eq 1 "$(boot_sigs "$BUILD/patched.test" -u DSTSEED)" \
	"patched, DSTSEED unset: one signature in $RUNS processes"
nboot0=$(boot_sigs "$BUILD/patched.test" DSTSEED=0)
if [ "$nboot0" -lt 2 ] && [ "$RUNS" -ge 2 ]; then
	echo "  WARN patched, DSTSEED=0: $nboot0 signature(s) (expected several)"
else
	echo "  ok   patched, DSTSEED=0: $nboot0 distinct signatures (seam off)"
fi

echo "== the seed bites =="
if [ "$n42" = 1 ] && [ -n "$(sig_at "$BUILD/patched.test" TestSeededScheduling 7)" ]; then
	s42=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestSeededScheduling$' 2>&1 | awk '$1=="RESEED"{print $4,$5}')
	s7=$(DSTSEED=7 "$BUILD/patched.test" -test.run '^TestSeededScheduling$' 2>&1 | awk '$1=="RESEED"{print $4,$5}')
	if [ "$s42" = "$s7" ]; then
		echo "  WARN seed 7 gave the same signature as seed 42 ($s42)"
	else
		echo "  ok   seed 42 and seed 7 differ"
	fi
fi

echo
echo "== cross-process decision addresses (seed 42, 3 processes) =="
addr=$(for _ in 1 2 3; do
	DSTSEED=42 "$BUILD/patched.test" -test.run '^TestDecisionAddresses$' 2>&1 | grep -E '^ADDR'
done | sort -u | wc -l | tr -d ' ')
assert_eq 1 "$addr" "decision addresses identical across 3 processes"

# ---- feature gates: every instrument on by default, overridable, fail-closed ----
if "$BUILD/patched.test" -test.list '^TestFeatureGates$' 2>/dev/null | grep -q TestFeatureGates; then
	echo "== feature gates: on by default, one env var each =="
	gates() { env "$@" "$BUILD/patched.test" -test.run '^TestFeatureGates$' 2>&1 | grep '^GATES'; }
	gate_field() {
		printf '%s\n' "$1" | awk -v f="$2" '{for(i=1;i<=NF;i++){split($i,kv,"="); if(kv[1]==f) print kv[2]}}'
	}
	flag_sum() { # how many of the five on/off instruments are on
		printf '%s\n' "$1" | awk '{s=0; for(i=1;i<=NF;i++){split($i,kv,"="); if(kv[1]~/^(reach|locks|ident|esc|trace)$/) s+=kv[2]} print s}'
	}
	def=$(gates DSTSEED=42)
	printf '%s\n' "$def" | sed 's/^/       /'
	assert_eq 42 "$(gate_field "$def" seed)" "default: seed"
	assert_eq 5 "$(flag_sum "$def")" "default: all five flag instruments on"
	for spec in DSTREACH:reach DSTLOCKS:locks DSTIDENT:ident DSTESC:esc DSTTRACE:trace; do
		env_name=${spec%%:*}
		field=${spec##*:}
		line=$(gates DSTSEED=42 "$env_name=0")
		assert_eq 0 "$(gate_field "$line" "$field")" "$env_name=0 -> $field=0"
		assert_eq 4 "$(flag_sum "$line")" "$env_name=0 -> moved exactly one flag"
	done
	assert_eq 2 "$(gate_field "$(gates DSTSEED=42 DSTREPLAY=2)" replay)" "DSTREPLAY=2 -> replay=2"
	assert_eq 3 "$(gate_field "$(gates DSTSEED=42 DSSWEEP=3)" sweep)" "DSSWEEP=3 -> sweep=3"
	# Fail closed: a value the runtime does not understand must stop the process,
	# not leave an instrument in a state nobody asked for.
	if out=$(DSTSEED=42 DSTREACH=2 "$BUILD/patched.test" -test.run '^TestFeatureGates$' 2>&1); then
		echo "  FAIL DSTREACH=2 was accepted"; FAIL=1
	elif printf '%s\n' "$out" | grep -q 'DSTREACH is out of range'; then
		echo "  ok   DSTREACH=2 refused: fail-closed"
	else
		echo "  FAIL DSTREACH=2 failed for an unexpected reason:"
		printf '%s\n' "$out" | head -3 | sed 's/^/       /'
		FAIL=1
	fi

	echo "== the new defaults move no decision =="
	sig_with_env() { env "$@" "$BUILD/patched.test" -test.run '^TestSeededScheduling$' 2>&1 | awk '$1=="RESEED"{print $4,$5}'; }
	ndef=$(sig_with_env DSTSEED=42)
	for g in DSTTRACE DSTIDENT DSTESC DSTREPLAY; do
		assert_eq "$ndef" "$(sig_with_env DSTSEED=42 "$g=0")" "$g=0 vs default: same SELECT/ORDER"
	done
fi

echo
if "$BUILD/patched.test" -test.list '^TestReachRun$' 2>/dev/null | grep -q TestReachRun; then
	echo "== feature A: site/actor reach map =="
	run_reach() { CHECK_REACH="$1" DSTSEED=42 "$BUILD/patched.test" -test.run '^TestReachRun$' 2>&1; }
	off_line=$(run_reach 0 | awk '$1=="RESEED"{print $4,$5}')
	on_line=$(run_reach 1 | awk '$1=="RESEED"{print $4,$5}')
	assert_eq "$off_line" "$on_line" "reach off/on: same SELECT/ORDER"
	rd=$(run_reach 1)
	echo "$rd" | grep -q '^REACH site=3 ' && echo "  ok   select site reached" || { echo "  FAIL select site not reached"; FAIL=1; }
	echo "$rd" | grep -q '^REACH site=1 ' && { echo "  FAIL runq site reached with the run-queue FIFO"; FAIL=1; } || echo "  ok   runq site idle (run-queue FIFO)"
	rdf=$(DSTSCHED_FIFO=0 run_reach 1)
	echo "$rdf" | grep -q '^REACH site=1 ' && echo "  ok   runq site reached with the stock tie-break" || { echo "  FAIL runq site not reached with DSTSCHED_FIFO=0"; FAIL=1; }
	echo "$rd" | grep -E '^REACH' | sed 's/^/       /'
fi

# ---- feature C+F: identity + leak attribution ----
if "$BUILD/patched.test" -test.list '^TestIdentityAndLeaks$' 2>/dev/null | grep -q TestIdentityAndLeaks; then
	echo "== feature C+F: actor identity + leak by spawn site =="
	out=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestIdentityAndLeaks$' 2>&1)
	rc=$?
	if [ $rc -eq 0 ]; then
		echo "  ok   survivors attributed to parent + spawn site + blocking site"
	else
		echo "  FAIL TestIdentityAndLeaks (exit $rc)"
		FAIL=1
	fi
	printf '%s\n' "$out" | grep -E '^(IDENT|LEAK)' | sed 's/^/       /'
fi

# ---- feature B: clock/syscall escapes ----
if "$BUILD/patched.test" -test.list '^TestClockEscapes$' 2>/dev/null | grep -q TestClockEscapes; then
	echo "== feature B: real syscalls from inside a bubble =="
	out=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestClockEscapes$' 2>&1)
	rc=$?
	if [ $rc -eq 0 ]; then
		echo "  ok   pure bubble makes zero escapes; a real read makes nonzero"
	else
		echo "  FAIL TestClockEscapes (exit $rc)"
		FAIL=1
	fi
	printf '%s\n' "$out" | grep -E '^ESCAPE' | sed 's/^/       /'
fi

# ---- feature D: DSSWEEP switch-delay injection ----
if "$BUILD/patched.test" -test.list '^TestSwitchDelay$' 2>/dev/null | grep -q TestSwitchDelay; then
	echo "== feature D: DSSWEEP switch-delay injection =="
	delay_total() { printf '%s\n' "$1" | awk '$1=="DELAY"{for(i=1;i<=NF;i++) if($i ~ /^delay_total=/){sub("delay_total=","",$i); print $i}}'; }
	d0=$(DSSWEEP=0 DSTSEED=42 "$BUILD/patched.test" -test.run '^TestSwitchDelay$' 2>&1)
	d3=$(DSSWEEP=3 DSTSEED=42 "$BUILD/patched.test" -test.run '^TestSwitchDelay$' 2>&1)
	o0=$(printf '%s\n' "$d0" | awk '$1=="RESEED"{print $4,$5}')
	o3=$(printf '%s\n' "$d3" | awk '$1=="RESEED"{print $4,$5}')
	t0=$(delay_total "$d0")
	t3=$(delay_total "$d3")
	assert_eq 0 "$t0" "k=0 takes no delay (identity)"
	if [ "${t3:-0}" -gt 0 ] 2>/dev/null; then
		echo "  ok   k=3 took $t3 yields (injector armed)"
	else
		echo "  FAIL k=3 took no delay"; FAIL=1
	fi
	assert_eq "$o0" "$o3" "outcome stays declared across k"
	printf '%s\n' "$d0" | grep -E '^DELAY' | sed 's/^/       /'
	printf '%s\n' "$d3" | grep -E '^DELAY' | sed 's/^/       /'
fi

# ---- lock acquisition accounting ----
if "$BUILD/patched.test" -test.list '^TestLockAccounting$' 2>/dev/null | grep -q TestLockAccounting; then
	echo "== lock acquisition accounting =="
	out=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestLockAccounting$' 2>&1)
	rc=$?
	if [ $rc -eq 0 ]; then
		echo "  ok   uncontended costs nothing; contended records slow path, block, and failed tries"
	else
		echo "  FAIL TestLockAccounting (exit $rc)"
		FAIL=1
	fi
	printf '%s\n' "$out" | grep -E '^LOCK' | sed 's/^/       /'
	# Neutrality across processes: the counters must not move the run.
	loff=$(CHECK_LOCK=0 DSTSEED=42 "$BUILD/patched.test" -test.run '^TestLockRun$' 2>&1 | awk '$1=="RESEED"{print $4,$5}')
	lon=$(CHECK_LOCK=1 DSTSEED=42 "$BUILD/patched.test" -test.run '^TestLockRun$' 2>&1 | awk '$1=="RESEED"{print $4,$5}')
	assert_eq "$loff" "$lon" "lock counters off/on: same SELECT/ORDER"
	CHECK_LOCK=1 DSTSEED=42 "$BUILD/patched.test" -test.run '^TestLockRun$' 2>&1 | grep -E '^LOCKRUN' | sed 's/^/       /'
fi

if "$BUILD/patched.test" -test.list '^TestFaultMagnitude$' 2>/dev/null | grep -q TestFaultMagnitude; then
	echo "== fault magnitude: clock transform + deadline scale =="

	run_fault() { # run_fault <env...> -> the test's own lines
		env "$@" DSTSEED=42 "$BUILD/patched.test" -test.run '^TestFaultMagnitude$' 2>&1
	}
	stat_of() { # stat_of <output> <field> -> value
		printf '%s\n' "$1" | awk -v f="$2" '$1=="FAULTSTATS"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]==f)print kv[2]}}'
	}
	skew_of() { # skew_of <output> -> the offset the RUNTIME read back, in ms
		printf '%s\n' "$1" | awk '$1=="FAULTCFG"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]=="skew_offset_ms")print kv[2]}}'
	}
	elapsed_of() { # elapsed_of <output> -> the workload's virtual elapsed ms
		printf '%s\n' "$1" | awk '$1=="FAULTRUN"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]=="elapsed_ms")print kv[2]}}'
	}

	# Arm 1: off. No fault env -- the identity, and the baseline the other two
	# arms must differ from.
	off=$(run_fault X=1)
	printf '%s\n' "$off" | grep -E '^(FAULTCFG|FAULTSTATS|FAULTRUN)' | sed 's/^/       /'
	assert_eq 0 "$(stat_of "$off" armed)"  "fault off: armed"
	assert_eq 0 "$(stat_of "$off" fired)"  "fault off: fired (identity)"
	off_elapsed=$(elapsed_of "$off")

	# Cross-process determinism with the fault module present but unarmed.
	off_sigs=$(for _ in 1 2 3; do
		run_fault X=1 | awk '$1=="RESEED"{print $4,$5}'
	done | sort -u | wc -l | tr -d ' ')
	assert_eq 1 "$off_sigs" "fault off: one signature in 3 processes"

	# Neutrality against the module being ABSENT, not merely unarmed.
	nf_sig=$(DSTSEED=42 "$BUILD/nofaults.test" -test.run '^TestSeededScheduling$' 2>&1 | awk '$1=="RESEED"{print $4,$5}')
	p_sig=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestSeededScheduling$' 2>&1 | awk '$1=="RESEED"{print $4,$5}')
	assert_eq "$nf_sig" "$p_sig" "no-faults build == fault module present but off"

	# Arm 2: deadline window halves every sleep.
	dl=$(run_fault DSTDEADLINE=0:0:500)
	printf '%s\n' "$dl" | grep -E '^(FAULTCFG|FAULTSTATS|FAULTREC|FAULTRUN)' | sed 's/^/       /'
	assert_eq 1 "$(stat_of "$dl" reached)" "deadline window: reached"
	if [ "$(stat_of "$dl" fired)" -gt 0 ] 2>/dev/null; then
		echo "  ok   deadline window: fired ($(stat_of "$dl" fired))"
	else
		echo "  FAIL deadline window: fired=0 (armed but never bit)"; FAIL=1
	fi
	dl_elapsed=$(elapsed_of "$dl")
	if [ "${dl_elapsed:-0}" -lt "${off_elapsed:-0}" ] 2>/dev/null; then
		echo "  ok   deadline window: workload elapsed ${off_elapsed}ms -> ${dl_elapsed}ms"
	else
		echo "  FAIL deadline window: elapsed ${dl_elapsed}ms did not shrink from ${off_elapsed}ms"; FAIL=1
	fi

	dlgo=$(run_fault DSTDEADLINE=0:0:500 DSTFAULT_GO=1)
	assert_eq "$(printf '%s\n' "$dl" | grep '^FAULTCFG')" \
	          "$(printf '%s\n' "$dlgo" | grep '^FAULTCFG')" \
	          "Go-declared == env-declared: FAULTCFG"
	go_elapsed=$(elapsed_of "$dlgo")
	dl_elapsed=$(elapsed_of "$dl")
	assert_eq "$dl_elapsed" "$go_elapsed" "Go-declared == env-declared: elapsed virtual ms"

	if DSTDEADLINE=0:0:800 "$BUILD/patched.test" -test.run '^TestFaultDeadlineNeverArmsAPastSleep$' >/tmp/deadline-past.log 2>&1; then
		echo "  ok   early deadline: a sub-nanosecond sleep stays in the future"
	else
		echo "  FAIL early deadline: $(grep -m1 -E 'fatal error|FAIL|panic' /tmp/deadline-past.log)"; FAIL=1
	fi

	# Arm 3: clock window doubles the advance between events, so deadlines
	# land LATE and simultaneous timers fire as one herd.
	ck=$(run_fault DSTCLOCK=0:0:2000)
	printf '%s\n' "$ck" | grep -E '^(FAULTCFG|FAULTSTATS|FAULTREC|FAULTRUN)' | sed 's/^/       /'
	assert_eq 1 "$(stat_of "$ck" reached)" "clock window: reached"
	if [ "$(stat_of "$ck" fired)" -gt 0 ] 2>/dev/null; then
		echo "  ok   clock window: fired ($(stat_of "$ck" fired))"
	else
		echo "  FAIL clock window: fired=0 (armed but never bit)"; FAIL=1
	fi
	ck_elapsed=$(elapsed_of "$ck")
	if [ "${ck_elapsed:-0}" -gt "${off_elapsed:-0}" ] 2>/dev/null; then
		echo "  ok   clock window: deadlines late, workload elapsed ${off_elapsed}ms -> ${ck_elapsed}ms"
	else
		echo "  FAIL clock window: elapsed ${ck_elapsed}ms did not grow from ${off_elapsed}ms (progress contract)"; FAIL=1
	fi

	sk=$(run_fault DSTFAULT_SKEW=1000)
	printf '%s\n' "$sk" | grep -E '^(FAULTCFG|FAULTSTATS|FAULTREC|FAULTRUN)' | sed 's/^/       /'
	assert_eq 1 "$(stat_of "$sk" armed)" "skew window: armed"
	assert_eq 1 "$(stat_of "$sk" reached)" "skew window: reached"
	assert_eq 1 "$(stat_of "$sk" fired)" "skew window: fired ONCE (a jump, not a per-advance transform)"
	assert_eq 1000 "$(skew_of "$sk")" "skew window: the runtime read the offset as ms (slot-kind contract)"
	sk_elapsed=$(elapsed_of "$sk")
	if [ "${sk_elapsed:-0}" -ge 1000 ] 2>/dev/null; then
		echo "  ok   skew window: the clock jumped, workload elapsed ${off_elapsed}ms -> ${sk_elapsed}ms"
	else
		echo "  FAIL skew window: elapsed ${sk_elapsed}ms shows no jump (the offset was 1000ms)"; FAIL=1
	fi
	# The activation must be recorded under the skew's OWN kind number, or the two sides have
	# drifted apart on the number that is the contract.
	if printf '%s\n' "$sk" | grep -q '^FAULTREC kind=7 '; then
		echo "  ok   skew window: activation recorded as kind 7 (the machine plane's slot kind)"
	else
		echo "  FAIL skew window: no FAULTREC with kind=7"; FAIL=1
	fi

	if out=$(run_fault DSTFAULT_SKEW=0); then
		echo "  FAIL a skew with Offset=0 was accepted (armed and inert)"; FAIL=1
	else
		printf '%s\n' "$out" | grep -q 'skew declares Offset=0' \
			&& echo "  ok   a skew with Offset=0 is refused (fail-closed)" \
			|| { echo "  FAIL skew Offset=0: wrong failure: $(printf '%s\n' "$out" | tail -2 | tr '\n' ' ')"; FAIL=1; }
	fi

	# Arm 4: a malformed spec must throw, not silently disable the fault.
	if out=$(DSTCLOCK=not-a-spec "$BUILD/patched.test" -test.run '^TestFaultMagnitude$' 2>&1); then
		echo "  FAIL malformed DSTCLOCK was accepted"; FAIL=1
	else
		printf '%s\n' "$out" | grep -q 'malformed DSTCLOCK' \
			&& echo "  ok   malformed DSTCLOCK throws (fail-closed)" \
			|| { echo "  FAIL malformed DSTCLOCK: wrong failure"; FAIL=1; }
	fi
fi

if "$BUILD/patched.test" -test.list '^TestFaultSelective$' 2>/dev/null | grep -q TestFaultSelective; then
	echo "== fault selective: lost wakeup + stranded goroutine =="

	run_sel() { # run_sel <env...> -> the test's own lines (bounded)
		env "$@" DSTSEED=42 timeout 60 "$BUILD/patched.test" -test.run '^TestFaultSelective$' 2>&1
	}
	sel_field() {
		printf '%s\n' "$1" | awk -v f="$2" '$1=="FAULTSTATS"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]==f)print kv[2]}}'
	}

	# Arm 1: off. The workload completes.
	if off=$(run_sel X=1); then
		echo "  ok   selective off: workload completes"
	else
		echo "  FAIL selective off: workload did not complete unarmed"; FAIL=1
	fi
	printf '%s\n' "$off" | grep -E '^(FAULTCFG|FAULTSTATS|SELECTIVE)' | sed 's/^/       /'
	assert_eq 0 "$(sel_field "$off" armed)" "selective off: armed"

	# Arm 2: armed, window in the future. Completes, and the difference between
	# "armed" and "reached" is visible -- the failure state.
	if fut=$(run_sel DSTLOSTWAKE=60000:120000:1000); then
		echo "  ok   armed-but-unreached: workload completes"
	else
		echo "  FAIL armed-but-unreached: did not complete"; FAIL=1
	fi
	printf '%s\n' "$fut" | grep -E '^(FAULTCFG|FAULTSTATS)' | sed 's/^/       /'
	assert_eq 1 "$(sel_field "$fut" armed)"   "future window: armed"
	assert_eq 0 "$(sel_field "$fut" reached)" "future window: reached (loud, not silent)"
	assert_eq 0 "$(sel_field "$fut" fired)"   "future window: fired"

	# Arm 3: lost wakeup, window open at 100%. A waiter parks forever, so the
	# remaining goroutines block and synctest reports a bubble deadlock.
	if out=$(run_sel DSTLOSTWAKE=0:0:1000); then
		echo "  FAIL lost wakeup bit nothing: the run completed"; FAIL=1
	else
		if printf '%s\n' "$out" | grep -q 'deadlock'; then
			echo "  ok   lost wakeup: waiter parked forever -> $(printf '%s\n' "$out" | grep -m1 -o 'deadlock: [a-z ]*')"
		else
			echo "  FAIL lost wakeup: failed for the wrong reason"; FAIL=1
		fi
	fi
	printf '%s\n' "$out" | grep -E 'completed=' | sed 's/^/       /' || true

	# Arm 4: strand, window open at 100%. The stranded goroutine stays _Grunnable
	# and never runs, so the work it owed never happens.
	if out=$(run_sel DSTSTRAND=0:0:1000); then
		echo "  FAIL strand bit nothing: the run completed"; FAIL=1
	else
		echo "  ok   strand: work never completes (exit $(printf '%s' "$?"))"
	fi
	printf '%s\n' "$out" | grep -E 'deadlock|completed=' | sed 's/^/       /' || true
fi

if "$BUILD/patched.test" -test.list '^TestIOFault$' 2>/dev/null | grep -q TestIOFault; then
	echo "== machine.io: the fd data path =="

	# Arm 1: off. The identity, and the baseline the armed arm must differ from.
	io_off=$(env DSTSEED=42 "$BUILD/patched.test" -test.run '^TestIOFault$' 2>&1)
	printf '%s\n' "$io_off" | grep -E '^IORUN' | sed 's/^/       /'
	io_off_ms=$(printf '%s\n' "$io_off" | awk '$1=="IORUN"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]=="elapsed_ms")print kv[2]}}')
	if [ "${io_off_ms:-99}" -lt 15 ]; then
		echo "  ok   io off: two operations in ${io_off_ms}ms (identity)"
	else
		echo "  FAIL io off: ${io_off_ms}ms with no fault declared"; FAIL=1
	fi

	# Arm 2: armed. Every operation delayed 20ms of VIRTUAL time (so no wall clock is spent), and
	# reads failed with an injected EIO while writes succeed.
	io_on=$(env DSTSEED=42 DSTFAULT_IO=1 "$BUILD/patched.test" -test.run '^TestIOFault$' 2>&1)
	printf '%s\n' "$io_on" | grep -E '^IORUN' | sed 's/^/       /'
	io_on_ms=$(printf '%s\n' "$io_on" | awk '$1=="IORUN"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]=="elapsed_ms")print kv[2]}}')
	if [ "${io_on_ms:-0}" -ge 40 ]; then
		echo "  ok   io delay: two operations in ${io_on_ms}ms virtual (2 x 20ms declared)"
	else
		echo "  FAIL io delay: ${io_on_ms}ms, expected >= 40"; FAIL=1
	fi
	if printf '%s\n' "$io_on" | grep -q 'fail_injected=1'; then
		echo "  ok   io fail: the read carried an injected EIO"
	else
		echo "  FAIL io fail: no injected error on the read"; FAIL=1
	fi
fi

if "$BUILD/patched.test" -test.list '^TestFaultTimerDrop$' 2>/dev/null | grep -q TestFaultTimerDrop; then
	echo "== fault surface: timer drop (A4) + seed collapse (G2) =="

	# A4: the sleep resolves at maxWhen, not at 10ms -- a deferral, not a hang.
	td() { env "$@" DSTSEED=42 timeout 60 "$BUILD/patched.test" -test.run '^TestFaultTimerDrop$' 2>&1 | awk '$1=="TIMERRUN"{for(i=1;i<=NF;i++){split($i,kv,"=");if(kv[1]=="elapsed_ms")print kv[2]}}'; }
	td_off=$(td X=1); td_on=$(td DSTTIMERDROP=0:0:1000)
	if [ "${td_off:-0}" -lt 1000 ] 2>/dev/null; then
		echo "  ok   timer drop off: sleep resolved at ${td_off}ms"
	else
		echo "  FAIL timer drop off: elapsed ${td_off}ms (expected ~10)"; FAIL=1
	fi
	if [ "${td_on:-0}" -gt 1000000 ] 2>/dev/null; then
		echo "  ok   timer drop on: deadline deferred, sleep resolved at ${td_on}ms"
	else
		echo "  FAIL timer drop on: elapsed ${td_on}ms did not jump to maxWhen"; FAIL=1
	fi

	# G2: two independent generators agree once every seed collapses to one.
	sc() { env "$@" DSTSEED=42 timeout 60 "$BUILD/patched.test" -test.run '^TestFaultSeedCollapse$' 2>&1 | awk '$1=="SEEDCOLLAPSE"{print $4}'; }
	assert_eq "distinct=2" "$(sc X=1)" "seed collapse off: two generators differ"
	assert_eq "distinct=1" "$(sc DSTSEEDCOLLAPSE=0:0:1000)" "seed collapse on: one seed for all"
fi

echo
# ---- net seam: neutrality in both arms, routing in the patched arm ----
if "$BUILD/patched.test" -test.list '^TestNetSeam' 2>/dev/null | grep -q TestNetSeam; then
	echo "== net seam: neutrality and routing =="
	for arm in stock patched; do
		line=$(DSTSEED=42 "$BUILD/$arm.test" -test.run '^TestNetSeamNeutral$' 2>&1 |
			grep -E '^NETSEAM neutral=ok' | head -1)
		assert_eq "NETSEAM neutral=ok" "${line%% addr=*}" "$arm arm: unregistered net seam is invisible"
	done
	# Routing only exists in the patched arm -- there is no net.dstNetRegister to
	# link against a stock toolchain.
	out=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestNetSeamRoutes$' 2>&1); rc=$?
	if [ $rc -eq 0 ] && printf '%s\n' "$out" | grep -q '^NETSEAM routes=ok'; then
		echo "  ok   dial + listen interception, stock coexistence, re-entrancy guard"
		printf '%s\n' "$out" | grep -E '^NETSEAM' | sed 's/^/       /'
	else
		echo "  FAIL TestNetSeamRoutes (exit $rc)"
		printf '%s\n' "$out" | tail -20 | sed 's/^/       /'
		FAIL=1
	fi
fi

echo
# ---- a channel made before the bubble must not freeze it ----
if "$BUILD/patched.test" -test.list '^TestBubbleAdoption$' 2>/dev/null | grep -q TestBubbleAdoption; then
	echo "== bubble adoption: a select on a package-init channel =="
	out=$(DSTSEED=42 "$BUILD/patched.test" -test.run '^TestBubbleAdoption$' 2>&1); rc=$?
	if [ $rc -eq 0 ] && printf '%s\n' "$out" | grep -q '^ADOPT '; then
		echo "  ok   the foreign case is idle, so the clock advanced"
		printf '%s\n' "$out" | grep -E '^ADOPT' | sed 's/^/       /'
	else
		echo "  FAIL TestBubbleAdoption (exit $rc): the clock did not advance"
		FAIL=1
	fi
fi

echo
# ---- a mutex wait inside the bubble is idle, so a holder's virtual sleep can expire ----
if "$BUILD/patched.test" -test.list '^TestMutexWaitIsIdle$' 2>/dev/null | grep -q TestMutexWaitIsIdle; then
	echo "== mutex waits are idle: a lock held across a virtual sleep ==="
	for test in TestMutexWaitIsIdle TestRWMutexWaitIsIdle; do
		out=$(DSTSEED=42 "$BUILD/patched.test" -test.run "^$test\$" 2>&1); rc=$?
		if [ $rc -eq 0 ] && printf '%s\n' "$out" | grep -q '^IDLEMUTEX '; then
			echo "  ok   $test"
			printf '%s\n' "$out" | grep -E '^IDLEMUTEX' | sed 's/^/       /'
		else
			echo "  FAIL $test (exit $rc): a mutex waiter froze the clock"
			FAIL=1
		fi
	done
fi

echo
echo "== audit census covers the seam-added modules =="
if aud=$(cd "$SEAM/audit" && go run . -goroot "$(GOTOOLCHAIN=local go env GOROOT)" -patched "$SEAM/patch" 2>&1); then
	if printf '%s\n' "$aud" | grep -q 'added modules: zz_seam_'; then
		printf '%s\n' "$aud" | grep -m1 'added modules:' | sed 's/^/  ok  /'
	else
		echo "  FAIL audit did not report the seam-added modules"; FAIL=1
	fi
else
	echo "  FAIL audit failed to run"; FAIL=1
fi
if (cd "$SEAM/audit" && go run . -goroot "$(GOTOOLCHAIN=local go env GOROOT)" -patched "$SEAM/patch/runtime" >/dev/null 2>&1); then
	echo "  FAIL audit accepted a package-subdir --patched (silently pristine)"; FAIL=1
else
	echo "  ok   package-subdir --patched fails closed"
fi
if audnet=$(cd "$SEAM/audit" && go run . -goroot "$(GOTOOLCHAIN=local go env GOROOT)" -patched "$SEAM/patch" -pkg net 2>&1); then
	if printf '%s\n' "$audnet" | grep -q 'added modules: zz_seam_net.go'; then
		printf '%s\n' "$audnet" | grep -m1 'added modules:' | sed 's/^/  ok  /'
	else
		echo "  FAIL audit -pkg net did not report net/zz_seam_net.go"; FAIL=1
	fi
else
	echo "  FAIL audit -pkg net failed to run"; FAIL=1
fi

echo
if [ "$FAIL" -eq 0 ]; then
	echo "CHECK PASS"
else
	echo "CHECK FAIL"
fi
exit "$FAIL"
