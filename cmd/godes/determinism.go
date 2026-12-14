package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

const determinismUsage = `godes bench determinism <bench|dir> [-n N] [-seeds 1,2,3] [-run REGEX] [-faults PROFILE] [-budget DUR] [-record DIR]

Run the same cell in N separate processes and compare the runner's canonical
record digest -- every field except runner.VolatileRecordFields -- for each arm.
The record digest already covers verdicts and evidence, so one comparison is
both. SEAMTRACE (events, hash) lines are compared positionally as well, and the
run's timeline.ndjson must be byte-identical: the two comparisons together say
the generic timeline is a function of the seed, not of the process.

  -n N          number of runs per seed (default 10)
  -seeds LIST   comma-separated seeds, each run in its own N processes (default 1)
  -run REGEX    go test -run selection passed to every process (default ^TestBench$)
  -faults PROFILE  fault profile passed to every process (default quiet)
  -budget DUR   wall budget passed to each cell (default 300s)
  -record DIR   record root (default out/determinism/<bench>); it is replaced
`

type detRecord struct {
	Path     string
	Rel      string
	Arm      string
	Key      string
	Digest   string
	Timeline string
	Outcome  string
}

type detEvent struct {
	Events int
	Hash   uint64
}

var seamTraceRE = regexp.MustCompile(`^SEAMTRACE events=(\d+) hash=(\d+)`)

func benchDeterminism(args []string) error { return runBenchDeterminism(args, os.Stdout, os.Stderr) }

func runBenchDeterminism(args []string, stdout, stderr io.Writer) error {
	targetArg, args := takePositional(args)
	fs := flag.NewFlagSet("bench determinism", flag.ContinueOnError)
	fs.SetOutput(stderr)
	n := fs.Int("n", 10, "number of separate processes per seed")
	seedsFlag := fs.String("seeds", "1", "comma-separated seeds")
	runFlag := fs.String("run", "^TestBench$", "go test -run selection")
	profileFlag := fs.String("faults", "", "fault profile passed to every process (default quiet)")
	budget := fs.String("budget", "300s", "wall budget per cell")
	record := fs.String("record", "", "record root (default out/determinism/<bench>)")
	fs.Usage = func() { fmt.Fprint(stderr, determinismUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	if fs.NArg() != 0 {
		return &exitErr{code: 2, err: errors.New("bench determinism: want exactly one bench or directory")}
	}
	if targetArg == "" {
		return &exitErr{code: 2, err: errors.New("bench determinism: want exactly one bench or directory")}
	}
	if *n < 2 {
		return &exitErr{code: 2, err: errors.New("bench determinism: -n must be at least 2")}
	}
	seeds, err := parseDetSeeds(*seedsFlag)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	if d, err := time.ParseDuration(*budget); err != nil || d <= 0 {
		return &exitErr{code: 2, err: fmt.Errorf("bench determinism: -budget %q is not a positive duration", *budget)}
	}

	target, err := resolveBenchTarget(targetArg)
	if err != nil {
		return err
	}
	root, err := benchRoot(target.dir)
	if err != nil {
		return err
	}
	name := targetDisplayName(target)
	base := *record
	if base == "" {
		where := root
		if target.path {
			where, err = os.Getwd()
			if err != nil {
				return err
			}
		}
		base = filepath.Join(where, "out", "determinism", name)
	} else if !filepath.IsAbs(base) {
		base, err = filepath.Abs(base)
		if err != nil {
			return err
		}
	}
	if err := os.RemoveAll(base); err != nil {
		return fmt.Errorf("bench determinism: clear %s: %w", base, err)
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return fmt.Errorf("bench determinism: create %s: %w", base, err)
	}

	runArg := name
	if target.path {
		runArg = target.dir
	}
	bud, _ := time.ParseDuration(*budget)
	testTimeout := (bud + 100*time.Second).Round(time.Second)
	if testTimeout <= bud {
		testTimeout = bud + time.Minute
	}

	var failures []string
	totalRecords, totalArms, totalTraces := 0, 0, 0
	for _, seed := range seeds {
		var (
			records [][]detRecord
			events  [][]detEvent
		)
		seedBase := filepath.Join(base, fmt.Sprintf("seed-%d", seed))
		if err := os.MkdirAll(seedBase, 0o755); err != nil {
			return fmt.Errorf("bench determinism: create %s: %w", seedBase, err)
		}
		for i := 1; i <= *n; i++ {
			runRoot := filepath.Join(seedBase, fmt.Sprintf("run-%d", i))
			cmdArgs := []string{"tool", "godes", "bench", runArg,
				"-seed", strconv.FormatInt(seed, 10), "-budget", *budget, "-record", runRoot}
			if *profileFlag != "" {
				cmdArgs = append(cmdArgs, "-faults", *profileFlag)
			}
			cmdArgs = append(cmdArgs, "--", "-timeout", testTimeout.String())
			if *runFlag != "" {
				cmdArgs = append(cmdArgs, "-run", *runFlag)
			}
			ctx, cancel := context.WithTimeout(context.Background(), bud+2*time.Minute)
			cmd := exec.CommandContext(ctx, "go", cmdArgs...)
			cmd.Dir = root
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			runErr := cmd.Run()
			cancel()

			text := out.String()
			_ = os.WriteFile(filepath.Join(seedBase, fmt.Sprintf("run-%d.log", i)), []byte(text), 0o644)
			recs, err := loadDetRecords(runRoot)
			if err != nil {
				return fmt.Errorf("bench determinism: seed %d run %d: %w", seed, i, err)
			}
			if len(recs) == 0 {
				return fmt.Errorf("bench determinism: seed %d run %d produced no record (exit %v): %s", seed, i, runErr, tailLines(text, 6))
			}
			if runErr != nil {
				fmt.Fprintf(stdout, "  warn  seed %d run %d exited %v; its records are present and are compared\n", seed, i, runErr)
			}
			records = append(records, recs)
			events = append(events, parseSeamTrace(text))
		}
		fmt.Fprintf(stdout, "determinism: seed=%d processes=%d\n", seed, *n)
		if err := compareDetRecords(records, stdout); err != nil {
			failures = append(failures, fmt.Sprintf("seed %d: %v", seed, err))
			continue
		}
		if err := compareDetTimelines(records, stdout); err != nil {
			failures = append(failures, fmt.Sprintf("seed %d: %v", seed, err))
			continue
		}
		if err := compareDetEvents(events, stdout); err != nil {
			failures = append(failures, fmt.Sprintf("seed %d: %v", seed, err))
			continue
		}
		totalRecords += countDetRecords(records)
		totalArms += countDetKeys(records)
		if len(events) > 0 {
			totalTraces += len(events[0])
		}
	}
	if len(failures) > 0 {
		return &exitErr{code: 1, err: fmt.Errorf("determinism: %s", strings.Join(failures, "; "))}
	}
	fmt.Fprintf(stdout, "determinism: bench=%s seeds=%s runs=%d records=%d arms=%d traces=%d PASS\n",
		name, *seedsFlag, *n, totalRecords, totalArms, totalTraces)
	return nil
}

// parseDetSeeds parses the comma-separated seed list; an empty list means seed 1.
func parseDetSeeds(spec string) ([]int64, error) {
	if strings.TrimSpace(spec) == "" {
		return []int64{1}, nil
	}
	parts := strings.Split(spec, ",")
	out := make([]int64, 0, len(parts))
	seen := map[int64]bool{}
	for _, part := range parts {
		v, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bench determinism: seed %q is not an integer", part)
		}
		if seen[v] {
			return nil, fmt.Errorf("bench determinism: seed %d is listed twice", v)
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, nil
}

func loadDetRecords(root string) ([]detRecord, error) {
	var out []detRecord
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var meta struct {
			Arm    string `json:"arm"`
			Output string `json:"outcome"`
		}
		if err := json.Unmarshal(b, &meta); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		digest, err := runner.CanonicalRecordDigest(b)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		timeline, err := timelineDigest(filepath.Join(filepath.Dir(path), runner.TimelineFileName))
		if err != nil {
			return err
		}
		out = append(out, detRecord{Path: path, Rel: rel, Arm: meta.Arm, Outcome: meta.Output, Digest: digest, Timeline: timeline})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	seen := map[string]int{}
	for i := range out {
		seen[out[i].Arm]++
		key := out[i].Arm
		if seen[out[i].Arm] > 1 {
			key = fmt.Sprintf("%s#%d", out[i].Arm, seen[out[i].Arm])
		}
		out[i].Key = key
	}
	return out, nil
}

func countDetRecords(runs [][]detRecord) int {
	n := 0
	for _, r := range runs {
		n += len(r)
	}
	return n
}

func countDetKeys(runs [][]detRecord) int {
	keys := map[string]bool{}
	for _, r := range runs {
		for _, rec := range r {
			keys[rec.Key] = true
		}
	}
	return len(keys)
}

func compareDetRecords(runs [][]detRecord, stdout io.Writer) error {
	keys := map[string]bool{}
	for _, run := range runs {
		for _, rec := range run {
			keys[rec.Key] = true
		}
	}
	var ordered []string
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)

	var problems []string
	for _, key := range ordered {
		var digests []string
		missing := 0
		for _, run := range runs {
			found := false
			for _, rec := range run {
				if rec.Key == key {
					digests = append(digests, rec.Digest)
					found = true
					break
				}
			}
			if !found {
				missing++
			}
		}
		distinct := map[string]bool{}
		for _, d := range digests {
			distinct[d] = true
		}
		if missing == 0 && len(distinct) == 1 {
			fmt.Fprintf(stdout, "  RECORD %-16s %d/%d identical digest=%s\n", key, len(digests), len(runs), digests[0])
			continue
		}
		problems = append(problems, key)
		if missing > 0 {
			fmt.Fprintf(stdout, "  RECORD %-16s %d/%d present, missing %d\n", key, len(digests), len(runs), missing)
		} else {
			fmt.Fprintf(stdout, "  RECORD %-16s %d distinct digests: %s\n", key, len(distinct), strings.Join(digests, " "))
		}
	}
	if len(problems) > 0 {
		return &exitErr{code: 1, err: fmt.Errorf("determinism: records moved between processes (%s)", strings.Join(problems, ", "))}
	}
	return nil
}

// timelineDigest is the byte digest of a run's timeline.ndjson, or "absent"
// when the file is not there. The file has no wall clock or host path, so two
// processes that ran one seed must produce the same bytes.
func timelineDigest(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// compareDetTimelines checks the generic timeline across processes. A run that
// finished normally but left no timeline is a failure, not a vacuous pass: the
// file is the evidence this comparison exists for.
func compareDetTimelines(runs [][]detRecord, stdout io.Writer) error {
	keys := map[string]bool{}
	for _, run := range runs {
		for _, rec := range run {
			keys[rec.Key] = true
		}
	}
	var ordered []string
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)
	var problems []string
	for _, key := range ordered {
		var digests []string
		missingFile := 0
		for _, run := range runs {
			found := false
			for _, rec := range run {
				if rec.Key != key {
					continue
				}
				found = true
				if rec.Timeline == "absent" && rec.Outcome == "ran" {
					missingFile++
				}
				digests = append(digests, rec.Timeline)
				break
			}
			if !found {
				missingFile++
			}
		}
		distinct := map[string]bool{}
		for _, d := range digests {
			distinct[d] = true
		}
		if missingFile == 0 && len(distinct) == 1 {
			digest := digests[0]
			if len(digest) > 16 {
				digest = digest[:16]
			}
			fmt.Fprintf(stdout, "  TIMELINE %-16s %d/%d identical sha256=%s\n", key, len(digests), len(runs), digest)
			continue
		}
		problems = append(problems, key)
		switch {
		case missingFile > 0:
			fmt.Fprintf(stdout, "  TIMELINE %-16s %d/%d present, %d missing (a finished run must write timeline.ndjson)\n", key, len(digests)-missingFile, len(runs), missingFile)
		default:
			fmt.Fprintf(stdout, "  TIMELINE %-16s %d distinct timelines: %s\n", key, len(distinct), strings.Join(digests, " "))
		}
	}
	if len(problems) > 0 {
		return &exitErr{code: 1, err: fmt.Errorf("determinism: timelines moved between processes (%s)", strings.Join(problems, ", "))}
	}
	return nil
}

func parseSeamTrace(text string) []detEvent {
	var out []detEvent
	for _, line := range strings.Split(text, "\n") {
		m := seamTraceRE.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		events, _ := strconv.Atoi(m[1])
		hash, _ := strconv.ParseUint(m[2], 10, 64)
		out = append(out, detEvent{Events: events, Hash: hash})
	}
	return out
}

func compareDetEvents(runs [][]detEvent, stdout io.Writer) error {
	if len(runs) == 0 || len(runs[0]) == 0 {
		return &exitErr{code: 1, err: errors.New("determinism: no SEAMTRACE lines (seam absent, or the trace was never enabled)")}
	}
	depth := len(runs[0])
	for _, run := range runs[1:] {
		if len(run) != depth {
			return &exitErr{code: 1, err: fmt.Errorf("determinism: trace counts differ between runs (%d vs %d)", depth, len(run))}
		}
	}
	for pos := 0; pos < depth; pos++ {
		first := runs[0][pos]
		same := true
		for _, run := range runs[1:] {
			if run[pos] != first {
				same = false
				break
			}
		}
		if !same {
			return &exitErr{code: 1, err: fmt.Errorf("determinism: event stream %d moved between processes", pos+1)}
		}
		fmt.Fprintf(stdout, "  EVENT  %-16d %d/%d identical events=%d hash=%d\n", pos+1, len(runs), len(runs), first.Events, first.Hash)
	}
	return nil
}

func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
