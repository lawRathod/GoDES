package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRecord(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const goodCheckRecord = `{"outcome":"ran","checks":[{"name":"x","state":"PASS"}],"fingerprint":"abc","series":[{"name":"q","unit":"count","points":[]}]}`

// TestCheckRecordTreeClassifiesRows pins every class: a complete row passes,
// and each kind of incomplete row is named rather than hidden.
func TestCheckRecordTreeClassifiesRows(t *testing.T) {
	root := t.TempDir()
	writeRecord(t, root, "good/record.json", goodCheckRecord)
	writeRecord(t, root, "na/record.json", `{"outcome":"ran","checks":[{"name":"x","state":"NA"}],"fingerprint":"abc","samples":"n/a: the world has no state worth a baseline"}`)
	writeRecord(t, root, "bad/record.json", `{"outcome":"ran","checks":[]}`)
	writeRecord(t, root, "noseries/record.json", `{"outcome":"ran","checks":[{"name":"x","state":"PASS"}],"fingerprint":"abc"}`)
	writeRecord(t, root, "aborted/record.json", `{"outcome":"budget-aborted","phase":"drive","wall_ms":60000}`)
	writeRecord(t, root, "aborted-bad/record.json", `{"outcome":"budget-aborted"}`)
	writeRecord(t, root, "driver/record.json", `{"outcome":"not-run","bench":"x","seed":1}`)
	writeRecord(t, root, "transcript/record.json", `{"source":"transcript","checks":[],"fingerprint":"","series":[]}`)
	writeRecord(t, root, "units/record.json", `{"outcome":"ran","checks":[{"name":"x","state":"PASS"}],"fingerprint":"abc","series":[{"name":"q","unit":""}]}`)
	writeRecord(t, root, "notjson/record.json", `{"outcome":`)

	audit, err := CheckRecordTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if audit.Files != 10 {
		t.Errorf("Files = %d, want 10", audit.Files)
	}
	want := RecordAudit{
		Files: 10, OK: 3, Aborted: 1, TranscriptDebt: 1, DriverDebt: 1, UnitsDebt: 1, Failed: 4,
	}
	got := audit
	got.Findings = nil
	if got.Files != want.Files || got.OK != want.OK || got.Aborted != want.Aborted ||
		got.TranscriptDebt != want.TranscriptDebt || got.DriverDebt != want.DriverDebt ||
		got.UnitsDebt != want.UnitsDebt || got.Failed != want.Failed {
		t.Errorf("audit = %+v, want %+v", got, want)
	}

	byKind := map[RecordFindingKind]int{}
	for _, f := range audit.Findings {
		byKind[f.Kind]++
	}
	if byKind[RecordFailed] != 4 || byKind[RecordAborted] != 1 || byKind[RecordTranscriptDebt] != 1 ||
		byKind[RecordDriverDebt] != 1 || byKind[RecordUnitsDebt] != 1 {
		t.Errorf("findings by kind = %v, want one per class and four failures", byKind)
	}

	// The failing control for each required field: a row that drops one is a
	// failure, not a pass with a footnote.
	for _, body := range []string{
		`{"outcome":"ran","fingerprint":"abc","series":[{"unit":"count"}]}`,
		`{"outcome":"ran","checks":[{"name":"x"}],"series":[{"unit":"count"}]}`,
		`{"outcome":"ran","checks":[{"name":"x"}],"fingerprint":"abc"}`,
	} {
		kind, detail, _ := checkRecordBytes([]byte(body))
		if kind != RecordFailed {
			t.Errorf("row %s: kind = %q (%s), want fail", body, kind, detail)
		}
	}
	if !strings.Contains(audit.Findings[0].Path, "record.json") {
		t.Error("a finding does not name its record file")
	}
}

// TestCheckRecordTreeRequiresADirectory keeps a typo from reading as a clean
// tree with zero rows.
func TestCheckRecordTreeRequiresADirectory(t *testing.T) {
	if _, err := CheckRecordTree(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("a missing root was accepted")
	}
	file := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(file, []byte(goodCheckRecord), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckRecordTree(file); err == nil {
		t.Fatal("a file was accepted as a record root")
	}
}

// TestCheckRecordFileMatchesTheTree gives the sweep a single-file check with
// the same classes as the tree audit.
func TestCheckRecordFileMatchesTheTree(t *testing.T) {
	root := t.TempDir()
	good := writeRecord(t, root, "good/record.json", goodCheckRecord)
	kind, _, err := CheckRecordFile(good)
	if err != nil || kind != "" {
		t.Fatalf("CheckRecordFile(good) = %q, %v; want a complete row", kind, err)
	}
	bad := writeRecord(t, root, "bad/record.json", `{"outcome":"ran"}`)
	kind, detail, err := CheckRecordFile(bad)
	if err != nil || kind != RecordFailed || !strings.Contains(detail, "no checks") {
		t.Fatalf("CheckRecordFile(bad) = %q, %q, %v; want the missing-checks failure", kind, detail, err)
	}
}

// TestCheckRecordTreeCleanTreeHasNoFindings is the positive direction: a tree
// of complete rows is clean, so the gate can be turned on.
func TestCheckRecordTreeCleanTreeHasNoFindings(t *testing.T) {
	root := t.TempDir()
	writeRecord(t, root, "a/record.json", goodCheckRecord)
	writeRecord(t, root, "b/record.json", goodCheckRecord)
	audit, err := CheckRecordTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if audit.OK != 2 || audit.Failed != 0 || audit.HasDebt() || len(audit.Findings) != 0 {
		t.Errorf("audit = %+v, want two clean rows", audit)
	}
}
