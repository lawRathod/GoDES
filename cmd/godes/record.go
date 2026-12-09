package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/lawRathod/GoDES/runner"
)

// recordCommand dispatches the record subcommands. Record validation lives in
// the runner package so a caller can use it without going through the CLI.
func recordCommand(args []string) error {
	if len(args) == 0 {
		return &exitErr{code: 2, err: errors.New("record: want check <root>")}
	}
	switch args[0] {
	case "check":
		return runRecordCheck(args[1:], os.Stdout, os.Stderr)
	case "-h", "--help", "help":
		fmt.Fprint(os.Stdout, recordUsage)
		return nil
	default:
		return &exitErr{code: 2, err: fmt.Errorf("record: unknown subcommand %q (want check)", args[0])}
	}
}

const recordUsage = `godes record check [<root>] [--strict]

Validate every record.json under <root> (default "out"). A usable row needs
checks, a fingerprint, and series -- or an explicit "samples": "n/a: <reason>".
Budget-aborted rows are counted separately; transcript and sweep-driver rows
are known debt. --strict exits 2 when any debt remains.
`

func runRecordCheck(args []string, stdout, stderr io.Writer) error {
	targetArg, args := takePositional(args)
	fs := flag.NewFlagSet("record check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	strict := fs.Bool("strict", false, "transcript/driver/unit debt is a failure too")
	fs.Usage = func() { fmt.Fprint(stderr, recordUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	root := "out"
	if targetArg != "" {
		root = targetArg
	}
	if fs.NArg() > 0 {
		return &exitErr{code: 2, err: errors.New("record check: want at most one root directory")}
	}

	audit, err := runner.CheckRecordTree(root)
	if err != nil {
		return err
	}
	for _, f := range audit.Findings {
		switch f.Kind {
		case runner.RecordAborted:
			fmt.Fprintf(stdout, "ABORTED %s: %s\n", f.Path, f.Detail)
		case runner.RecordTranscriptDebt:
			fmt.Fprintf(stdout, "DEBT %s: %s\n", f.Path, f.Detail)
		case runner.RecordDriverDebt:
			fmt.Fprintf(stdout, "DRIVER %s: %s\n", f.Path, f.Detail)
		case runner.RecordUnitsDebt:
			fmt.Fprintf(stdout, "UNITS %s: %s\n", f.Path, f.Detail)
		default:
			fmt.Fprintf(stdout, "FAIL %s: %s\n", f.Path, f.Detail)
		}
	}
	fmt.Fprintf(stdout, "record check: ok=%d aborted=%d transcript_debt=%d driver_debt=%d units_debt=%d fail=%d\n",
		audit.OK, audit.Aborted, audit.TranscriptDebt, audit.DriverDebt, audit.UnitsDebt, audit.Failed)
	if audit.Failed > 0 {
		return &exitErr{code: 1, err: fmt.Errorf("record check: %d row(s) are not usable", audit.Failed)}
	}
	if *strict && audit.HasDebt() {
		return &exitErr{code: 2, err: errors.New("record check: --strict and known debt remains")}
	}
	return nil
}
