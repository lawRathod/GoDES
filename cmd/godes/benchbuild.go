package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const benchBuildUsage = `godes bench build [<bench|dir>] [--full]

Build the bench modules (runner, bench/etcd, bench/temporal) the way CI does:
"go vet" by default, "go test -c" with --full. With a bench name or package
directory, build only that bench's quiet and fault arms.
`

// buildJob is one package to compile and the tags/overlay it needs.
type buildJob struct {
	Label   string
	Dir     string
	Pkg     string
	Tags    string
	Overlay string
}

func benchBuild(args []string) error { return runBenchBuild(args, os.Stdout, os.Stderr) }

func runBenchBuild(args []string, stdout, stderr io.Writer) error {
	targetArg, args := takePositional(args)
	fs := flag.NewFlagSet("bench build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	full := fs.Bool("full", false, "compile the test binary instead of vetting")
	fs.Usage = func() { fmt.Fprint(stderr, benchBuildUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	root, err := benchRoot("")
	if err != nil {
		return err
	}
	targets := fs.Args()
	if targetArg != "" {
		targets = append([]string{targetArg}, targets...)
	}
	if len(targets) > 1 {
		return &exitErr{code: 2, err: errors.New("bench build: want at most one bench or directory")}
	}
	jobs, err := benchBuildJobs(root, targets)
	if err != nil {
		return err
	}

	tmp := filepath.Join(os.Getenv("HOME"), ".cache", "go-tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return fmt.Errorf("bench build: create %s: %w", tmp, err)
	}
	fail := false
	for _, job := range jobs {
		verb := "go vet"
		cmdArgs := []string{"vet"}
		if *full {
			verb = "go test -c"
			cmdArgs = []string{"test", "-c", "-o", os.DevNull}
		}
		if job.Tags != "" {
			cmdArgs = append(cmdArgs, "-tags", job.Tags)
		}
		if job.Overlay != "" {
			cmdArgs = append(cmdArgs, "-overlay", job.Overlay)
		}
		cmdArgs = append(cmdArgs, job.Pkg)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		cmd := exec.CommandContext(ctx, "go", cmdArgs...)
		cmd.Dir = job.Dir
		cmd.Env = mergeEnv(os.Environ(), map[string]string{
			"GOFLAGS":  "-mod=readonly",
			"GOTMPDIR": tmp,
			"TMPDIR":   tmp,
		})
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		runErr := cmd.Run()
		cancel()

		suffix := ""
		if job.Tags != "" {
			suffix = " (" + job.Tags + ")"
		}
		if runErr == nil {
			fmt.Fprintf(stdout, "OK    %-32s %s%s\n", job.Label, verb, suffix)
			continue
		}
		fail = true
		fmt.Fprintf(stdout, "FAIL  %-32s %s%s\n", job.Label, verb, suffix)
		lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
		for i, line := range lines {
			if i == 4 {
				break
			}
			fmt.Fprintf(stdout, "        %s\n", line)
		}
	}
	if fail {
		fmt.Fprintln(stdout, "BENCHBUILD FAIL")
		return &exitErr{code: 1, err: errors.New("bench build: at least one package failed")}
	}
	fmt.Fprintln(stdout, "BENCHBUILD PASS")
	return nil
}

// benchBuildJobs is the build set. With no target it is the three modules CI
// builds; with a target it is that bench's quiet and fault arms, so a bench
// author can check both without running anything.
func benchBuildJobs(root string, targets []string) ([]buildJob, error) {
	overlay := filepath.Join(root, "runtime_overlay", "patch", "overlay.json")
	if len(targets) == 0 {
		for _, dir := range []string{filepath.Join(root, "bench", "etcd"), filepath.Join(root, "bench", "temporal")} {
			if err := checkBenchXSysDir(root, dir); err != nil {
				return nil, err
			}
		}
		return []buildJob{
			{Label: "runner", Dir: root, Pkg: "./...", Overlay: overlay},
			{Label: "bench/etcd", Dir: filepath.Join(root, "bench", "etcd"), Pkg: "./..."},
			{Label: "bench/temporal", Dir: filepath.Join(root, "bench", "temporal"), Pkg: "./...", Tags: "integration,dstseam", Overlay: overlay},
		}, nil
	}

	target, err := resolveBenchTarget(targets[0])
	if err != nil {
		return nil, err
	}
	dir, pkg := root, "./"+target.spec.Dir+"/"
	if target.path {
		dir, pkg = target.dir, "."
	} else if fileExists(filepath.Join(root, target.spec.Dir, "go.mod")) {
		dir, pkg = filepath.Join(root, target.spec.Dir), "./..."
	}
	if err := checkBenchXSysDir(root, dir); err != nil {
		return nil, err
	}
	var jobs []buildJob
	for _, arm := range []struct {
		label string
		tags  string
	}{
		{label: target.spec.Name + " quiet", tags: target.spec.QuietTags},
		{label: target.spec.Name + " fault", tags: target.spec.FaultTags},
	} {
		ov, err := overlayFor(root, arm.tags)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, buildJob{Label: arm.label, Dir: dir, Pkg: pkg, Tags: arm.tags, Overlay: ov})
	}
	return jobs, nil
}
