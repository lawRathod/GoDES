package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/lawRathod/GoDES/runner"
)

const branchUsage = `godes branch <record.json> -at N [-salt HEX] [-o DIR]

Rerun a record's world with every decision after its first N trace events
perturbed, and prove that the first N events are the record's own.

A branch is the record's command plus one more point on its branch path
(DST_BRANCH): once the trace has recorded N events, SALT is folded into every
later runtime decision and every seed substream draw. Nothing is snapshotted.
The rerun starts from zero, and because every decision before the moment is
the same pure function of the seed, its prefix is the record's prefix. Branch
checks that: every retained event and checkpoint hash below N must match the
record's, or the branch is refused and the first divergent event is named.
It then reports where the branch's trace first leaves the record's and how
its checks came out.

A record that is itself a branch is extended: N must lie past its last point.
The branch's record states its whole path in inputs.env, so

  go tool godes replay <output>/record.json

reruns it exactly.

  -at N       the moment: how many of the record's trace events to keep (1 to events-1)
  -salt HEX   the perturbation, up to 16 hex digits (default 1)
  -o DIR      output directory (default <record dir>/branches/at<N>-<salt>)
`

func branchCommand(args []string) error { return runBranch(args, os.Stdout, os.Stderr) }

func runBranch(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, branchUsage)
		return nil
	}
	target, rest := takePositional(args)
	fs := flag.NewFlagSet("branch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	at := fs.Uint64("at", 0, "the moment, in trace events")
	saltHex := fs.String("salt", "1", "the perturbation, in hex")
	outDir := fs.String("o", "", "output directory")
	fs.Usage = func() { fmt.Fprint(stderr, branchUsage) }
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	if target == "" || fs.NArg() > 0 {
		return &exitErr{code: 2, err: errors.New("branch: want exactly one record.json")}
	}
	salt, err := strconv.ParseUint(*saltHex, 16, 64)
	if err != nil {
		return &exitErr{code: 2, err: fmt.Errorf("branch: -salt %q is not up to 16 hex digits", *saltHex)}
	}

	rec, err := loadReplayRecord(target)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	in := rec.Inputs
	switch {
	case in == nil:
		return &exitErr{code: 1, err: fmt.Errorf("branch: %s predates replay inputs; it cannot be rerun", target)}
	case in.Kind != "bench" && in.Kind != "test":
		return &exitErr{code: 1, err: fmt.Errorf("branch: %s states inputs.kind=%q; want bench or test", target, in.Kind)}
	case in.Trace.Hash == "" || in.Trace.Events == 0:
		return &exitErr{code: 1, err: fmt.Errorf("branch: %s states no trace; there is no moment to branch from", target)}
	case *at == 0 || *at >= in.Trace.Events:
		return &exitErr{code: 2, err: fmt.Errorf("branch: -at must be between 1 and %d (the record has %d trace events)", in.Trace.Events-1, in.Trace.Events)}
	}
	if fi, err := os.Stat(in.Dir); err != nil || !fi.IsDir() {
		return &exitErr{code: 1, err: fmt.Errorf("branch: the record's working directory %s does not exist", in.Dir)}
	}
	parentTrace, err := readTraceFile(filepath.Join(filepath.Dir(target), "trace.events"))
	if err != nil {
		return &exitErr{code: 1, err: fmt.Errorf("branch: %s has no readable trace.events beside it, so the prefix cannot be checked: %w", target, err)}
	}
	path, err := runner.ParseBranch(in.Env[runner.BranchEnv])
	if err != nil {
		return &exitErr{code: 1, err: fmt.Errorf("branch: %s: %w", target, err)}
	}
	if n := len(path); n > 0 && *at <= path[n-1].At {
		return &exitErr{code: 2, err: fmt.Errorf("branch: %s is already a branch at event %d; -at must lie past it", target, path[n-1].At)}
	}
	if len(path) >= runner.BranchCap {
		return &exitErr{code: 1, err: fmt.Errorf("branch: %s already has %d branch points, the most a path keeps", target, len(path))}
	}
	path = append(path, runner.BranchPoint{At: *at, Salt: salt})

	root, err := replayRoot(in.Dir)
	if err != nil {
		return &exitErr{code: 1, err: err}
	}
	if err := checkReplayIdentity(rec, root); err != nil {
		return &exitErr{code: 1, err: err}
	}
	resolved := in.Shrunk
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(target), "shrink.json")); statErr == nil {
		resolved = true
	}

	value := runner.FormatBranch(path)
	fmt.Fprintf(stdout, "branch: %s=%s from %s (events=%d)\n", runner.BranchEnv, value, target, in.Trace.Events)
	env := withEnv(replayEnv(rec, resolved), map[string]string{runner.BranchEnv: value})
	end, endPath, _, _, err := rerunRecorded(rec, env, io.Discard, io.Discard)
	if err != nil {
		return err
	}
	branchTrace, err := readTraceFile(filepath.Join(filepath.Dir(endPath), "trace.events"))
	if err != nil {
		return &exitErr{code: 1, err: fmt.Errorf("branch: the rerun wrote no readable trace.events: %w", err)}
	}
	if end.Inputs == nil || end.Inputs.Env[runner.BranchEnv] != value {
		return &exitErr{code: 1, err: fmt.Errorf("branch: the rerun's record does not state %s=%s; the branch would not replay", runner.BranchEnv, value)}
	}
	res, err := branchPrefix(parentTrace, branchTrace, *at)
	if err != nil {
		return &exitErr{code: 1, err: fmt.Errorf("branch: refused: %w", err)}
	}

	out := *outDir
	if out == "" {
		out = filepath.Join(filepath.Dir(target), "branches", fmt.Sprintf("at%d-%016x", *at, salt))
	}
	if out, err = uniqueDir(out); err != nil {
		return &exitErr{code: 1, err: err}
	}
	if err := copyRunFiles("branch", filepath.Dir(endPath), out); err != nil {
		return &exitErr{code: 1, err: err}
	}
	if resolved {
		if err := markShrunkRecord(filepath.Join(out, "record.json")); err != nil {
			return &exitErr{code: 1, err: err}
		}
	}

	fmt.Fprintf(stdout, "branch: prefix verified: %s\n", res.verified)
	fmt.Fprintf(stdout, "branch: %s\n", res.suffix)
	parentOutcome, branchOutcome := outcomeOf(target), outcomeOf(filepath.Join(out, "record.json"))
	fmt.Fprintf(stdout, "branch: record %s; branch %s\n", parentOutcome, branchOutcome)
	fmt.Fprintf(stdout, "branch: wrote %s\n", filepath.Join(out, "record.json"))
	fmt.Fprintf(stdout, "branch: rerun it with: go tool godes replay %s\n", filepath.Join(out, "record.json"))
	return nil
}

// prefixResult says what the prefix comparison covered and where the branch
// left the record.
type prefixResult struct {
	verified string
	suffix   string
}

// branchPrefix proves that the branch's first `at` events are the parent's:
// every event both files retain below at must match, and so must every
// checkpoint that ends at or before it. It then names where the two traces
// first differ at or after the moment.
func branchPrefix(parent, branch traceFile, at uint64) (prefixResult, error) {
	if branch.eventsN < at {
		return prefixResult{}, fmt.Errorf("the branch recorded only %d events, so it never reached its moment at event %d", branch.eventsN, at)
	}
	pBy := make(map[uint64]traceEvent, len(parent.events))
	for _, e := range parent.events {
		pBy[e.Index] = e
	}
	var after []uint64
	compared := 0
	for _, b := range branch.events {
		p, ok := pBy[b.Index]
		if !ok {
			continue
		}
		if b.Index >= at {
			after = append(after, b.Index)
			continue
		}
		if !sameTraceEvent(p, b) {
			return prefixResult{}, fmt.Errorf("the prefix diverges at event %d, before the moment at %d: branch kind=%s goroutine=%d actor=%d, record kind=%s goroutine=%d actor=%d. "+
				"Something outside the seed decided this run; a branch from it would not be a branch of the record",
				b.Index, at, traceKindName(b.Kind), b.Goid, b.Actor, traceKindName(p.Kind), p.Goid, p.Actor)
		}
		compared++
	}
	checks := 0
	verbatim := min(parent.prefix, branch.prefix) // [0, verbatim) retained verbatim by both
	covered := min(verbatim, at)
	var lastCk uint64
	for i := 0; i < len(parent.checks) && i < len(branch.checks); i++ {
		pc, bc := parent.checks[i], branch.checks[i]
		if pc.End > at {
			break
		}
		if pc.Hash != bc.Hash {
			return prefixResult{}, fmt.Errorf("the prefix diverges in events (%d, %d], before the moment at %d: checkpoint hashes differ (record %d, branch %d)",
				lastCk, pc.End, at, pc.Hash, bc.Hash)
		}
		lastCk = pc.End
		checks++
	}
	res := prefixResult{verified: fmt.Sprintf("%d of the %d events before the moment match verbatim", compared, at)}
	if checks > 0 {
		res.verified += fmt.Sprintf(", and %d checkpoint hashes cover events [0, %d)", checks, lastCk)
	}
	if covered < at && lastCk < at {
		// Neither the retained events nor the checkpoints reach the moment:
		// the events between the last checkpoint and it are checked only
		// through the checkpoints after it, which a branch changes.
		gapFrom := lastCk
		if covered > gapFrom {
			gapFrom = covered
		}
		res.verified += fmt.Sprintf("; events [%d, %d) are retained by neither file and are not checked", gapFrom, at)
	}

	sort.Slice(after, func(i, j int) bool { return after[i] < after[j] })
	bBy := make(map[uint64]traceEvent, len(branch.events))
	for _, e := range branch.events {
		bBy[e.Index] = e
	}
	// A retained mismatch is exact only inside the prefix both files keep
	// verbatim; in the rolling tail an earlier, unretained event may already
	// differ, so the first differing checkpoint bounds it instead.
	for _, i := range after {
		if i >= verbatim {
			break
		}
		if p, b := pBy[i], bBy[i]; !sameTraceEvent(p, b) {
			res.suffix = fmt.Sprintf("the branch leaves the record at event %d, %d after the moment: branch kind=%s goroutine=%d, record kind=%s goroutine=%d",
				i, i-at, traceKindName(b.Kind), b.Goid, traceKindName(p.Kind), p.Goid)
			return res, nil
		}
	}
	prev := lastCk
	for i := checks; i < len(parent.checks) && i < len(branch.checks); i++ {
		if parent.checks[i].Hash != branch.checks[i].Hash {
			res.suffix = fmt.Sprintf("the branch leaves the record in events (%d, %d]; neither file retains that range verbatim", prev, parent.checks[i].End)
			return res, nil
		}
		prev = parent.checks[i].End
	}
	for _, i := range after {
		if p, b := pBy[i], bBy[i]; i >= verbatim && !sameTraceEvent(p, b) {
			res.suffix = fmt.Sprintf("the branch leaves the record at or before event %d, the first retained event that differs", i)
			return res, nil
		}
	}
	if parent.eventsN != branch.eventsN {
		res.suffix = fmt.Sprintf("the retained events agree; the branch ends at %d events, the record at %d", branch.eventsN, parent.eventsN)
		return res, nil
	}
	res.suffix = "the branch's retained trace is identical to the record's: the salt changed no decision this trace records"
	return res, nil
}

// outcomeOf summarises one record's outcome and failing checks for the report.
func outcomeOf(path string) string {
	rec, err := loadShrinkRecord(path)
	if err != nil {
		return "unreadable (" + err.Error() + ")"
	}
	testFailed := rec.Inputs != nil && rec.Inputs.TestFailed
	sig, err := signatureOf(rec.Outcome, rec.Checks, testFailed)
	if err != nil {
		return "passes (outcome " + rec.Outcome + ")"
	}
	return "fails: " + sig.String()
}
