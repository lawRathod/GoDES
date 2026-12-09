package runner

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RecordFindingKind is what a record-tree check concluded about one row.
type RecordFindingKind string

const (
	// RecordFailed is a row a reader would misread: it has no checks, no
	// fingerprint, or no series and no stated reason for the absence.
	RecordFailed RecordFindingKind = "fail"
	// RecordAborted is a row the wall budget killed. It is evidence of a
	// wedge, not a malformed row, and it is counted as its own class.
	RecordAborted RecordFindingKind = "aborted"
	// RecordTranscriptDebt is a row written by a synctest experiment driver
	// rather than a Bench. The driver conversion is known debt.
	RecordTranscriptDebt RecordFindingKind = "transcript"
	// RecordDriverDebt is a cell a sweep could not run far enough to produce
	// a row. The sweep writes the row so the dead cell is not invisible.
	RecordDriverDebt RecordFindingKind = "driver"
	// RecordUnitsDebt is a row whose series carry a measure without a unit.
	RecordUnitsDebt RecordFindingKind = "units"
)

// RecordFinding is one record-tree problem, with the file that carries it.
type RecordFinding struct {
	Path   string
	Kind   RecordFindingKind
	Detail string
}

// RecordAudit is the record-tree check's count per class, plus the findings a
// reader needs to address them.
type RecordAudit struct {
	Files          int
	OK             int
	Aborted        int
	TranscriptDebt int
	DriverDebt     int
	UnitsDebt      int
	Failed         int
	Findings       []RecordFinding
}

// HasDebt reports whether any class of known debt is present. Debt is not a
// malformed row, but --strict turns it into its own exit code.
func (a RecordAudit) HasDebt() bool {
	return a.TranscriptDebt > 0 || a.DriverDebt > 0 || a.UnitsDebt > 0
}

// CheckRecordTree validates every record.json under root. A record must carry
// the evidence a reader who is not the bench's author needs: checks, a
// fingerprint, and series -- or an explicit "samples": "n/a: <reason>".
// Rows a sweep driver wrote ("outcome": "not-run") and transcript rows are
// counted as debt; budget-aborted rows are accepted as their own class.
//
// The checks are deliberately read from the encoded document rather than the
// Record struct: a row written by an older schema must still be readable, and
// the audit must not depend on the current struct's field set.
func CheckRecordTree(root string) (RecordAudit, error) {
	var audit RecordAudit
	info, err := os.Stat(root)
	if err != nil {
		return audit, fmt.Errorf("record check: %w", err)
	}
	if !info.IsDir() {
		return audit, fmt.Errorf("record check: %s is not a directory", root)
	}
	var paths []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return audit, fmt.Errorf("record check: walking %s: %w", root, err)
	}
	sort.Strings(paths)

	for _, path := range paths {
		audit.Files++
		b, err := os.ReadFile(path)
		if err != nil {
			audit.fail(path, "unreadable: "+err.Error())
			continue
		}
		kind, detail, ok := checkRecordBytes(b)
		switch kind {
		case "":
			audit.OK++
		case RecordAborted:
			audit.Aborted++
		case RecordTranscriptDebt:
			audit.TranscriptDebt++
		case RecordDriverDebt:
			audit.DriverDebt++
		case RecordUnitsDebt:
			audit.UnitsDebt++
			if ok {
				audit.OK++
			}
		case RecordFailed:
			audit.Failed++
		}
		if kind != "" {
			audit.Findings = append(audit.Findings, RecordFinding{Path: path, Kind: kind, Detail: detail})
		}
	}
	return audit, nil
}

// CheckRecordFile classifies one record file exactly as CheckRecordTree does.
// The kind is "" for a complete row; a caller that treats known debt as
// acceptable (godes record check without --strict) can accept RecordUnitsDebt
// and reject the rest.
func CheckRecordFile(path string) (RecordFindingKind, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	kind, detail, _ := checkRecordBytes(b)
	return kind, detail, nil
}

func (a *RecordAudit) fail(path, detail string) {
	a.Failed++
	a.Findings = append(a.Findings, RecordFinding{Path: path, Kind: RecordFailed, Detail: detail})
}

// checkRecordDoc is the subset a validity check reads. Series is decoded only
// for its units; Samples distinguishes "no channel" from "an unfed channel".
type checkRecordDoc struct {
	Outcome     string            `json:"outcome"`
	Phase       string            `json:"phase"`
	WallMs      *int64            `json:"wall_ms"`
	Source      string            `json:"source"`
	Checks      []json.RawMessage `json:"checks"`
	Fingerprint string            `json:"fingerprint"`
	Series      []struct {
		Unit string `json:"unit"`
	} `json:"series"`
	Samples string `json:"samples"`
}

// checkRecordBytes classifies one encoded record. kind == "" means the row is
// complete. ok says whether a units-debt row also counts as a usable row (it
// does: a measure without a unit is debt, not a misread verdict).
func checkRecordBytes(b []byte) (kind RecordFindingKind, detail string, ok bool) {
	var rec checkRecordDoc
	if err := json.Unmarshal(b, &rec); err != nil {
		return RecordFailed, "unreadable: " + err.Error(), false
	}
	switch rec.Outcome {
	case "budget-aborted":
		if rec.Phase == "" || rec.WallMs == nil {
			return RecordFailed, "budget-aborted row without phase/wall_ms", false
		}
		return RecordAborted, "the wall budget killed the run", false
	case "not-run":
		return RecordDriverDebt, "a sweep driver wrote this row: the cell produced no record of its own", false
	}
	if rec.Source == "transcript" {
		var missing []string
		if len(rec.Checks) == 0 {
			missing = append(missing, "checks")
		}
		if rec.Fingerprint == "" {
			missing = append(missing, "fingerprint")
		}
		if len(rec.Series) == 0 {
			missing = append(missing, "series")
		}
		if len(missing) == 0 {
			return RecordTranscriptDebt, "transcript row (the driver is not a Bench yet)", false
		}
		return RecordTranscriptDebt, "transcript row, missing " + strings.Join(missing, ", "), false
	}

	var problems []string
	if len(rec.Checks) == 0 {
		problems = append(problems, "no checks")
	}
	if rec.Fingerprint == "" {
		problems = append(problems, "no fingerprint")
	}
	if len(rec.Series) == 0 && !strings.HasPrefix(rec.Samples, "n/a") {
		problems = append(problems, `no series (declare Samples, or "samples": "n/a: <reason>")`)
	}
	if len(problems) > 0 {
		return RecordFailed, strings.Join(problems, "; "), false
	}
	for _, s := range rec.Series {
		if s.Unit == "" {
			return RecordUnitsDebt, "series without a declared unit", true
		}
	}
	return "", "", true
}
