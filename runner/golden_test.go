package runner

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// sampleGoldenRecord carries one of every field group a record golden must
// cover, plus every volatile field. Keeping it as JSON (rather than a Record)
// lets the tests change one field at a time without inventing a typed value.
const sampleGoldenRecord = `{
  "bench": "workerpool",
  "seed": 1,
  "schema_version": 1,
  "exp": "quiet",
  "arm": "quiet",
  "profile": "quiet",
  "outcome": "ran",
  "commit": "abc1234",
  "toolchain": "go1.27.4",
  "tags": "dstseam",
  "overlay": "deadbeefdead",
  "at": "2026-12-08T17:53:14Z",
  "run_dir": "/home/user/out/workerpool/quiet/20261208T175314Z-s1",
  "world": {"Workers": 1, "Jobs": 32},
  "describe": "workers=1 jobs=32",
  "details": {"offered": 32, "succeeded": 21, "failed": 11, "virtual_ms": 66},
  "deadlines": {"drain": 142},
  "regime": {"Metrics": [{"Name": "queue_depth", "Peak": 0, "PeakDeviation": 1}]},
  "series": [{"name": "queue_depth", "points": [{"at_ms": 2, "v": 1}]}],
  "faults": {"declared": 0, "reached": 0, "fired": 0},
  "checks": [{"name": "every_job_settled", "state": "PASS", "detail": "offered=32 settled=32"}],
  "syscalls": {"unknown": 1, "by_number": [{"nr": 79, "count": 1}], "runtime_memory": 16709},
  "envelope": "world workers=1 jobs=32",
  "fingerprint": "b7ce3709ecb926df",
  "wall_ms": 5,
  "wall_ms_unread": "written inside the bubble"
}`

func digestOf(t *testing.T, record string) string {
	t.Helper()
	d, err := CanonicalRecordDigest([]byte(record))
	if err != nil {
		t.Fatalf("CanonicalRecordDigest: %v", err)
	}
	return d
}

// TestCanonicalRecordDigestCoversBehaviour proves the digest is a digest of
// what the run concluded and measured: one changed check, detail, regime or
// series value must change it.
func TestCanonicalRecordDigestCoversBehaviour(t *testing.T) {
	base := digestOf(t, sampleGoldenRecord)
	mutations := map[string][2]string{
		"check detail": {`"detail": "offered=32 settled=32"`, `"detail": "offered=32 settled=31"`},
		"check state":  {`"state": "PASS"`, `"state": "FAIL"`},
		"details":      {`"offered": 32`, `"offered": 33`},
		"regime":       {`"PeakDeviation": 1`, `"PeakDeviation": 2`},
		"series":       {`"v": 1`, `"v": 0`},
		"syscalls":     {`"unknown": 1`, `"unknown": 2`},
		"outcome":      {`"outcome": "ran"`, `"outcome": "run-failed"`},
	}
	for name, m := range mutations {
		changed := strings.Replace(sampleGoldenRecord, m[0], m[1], 1)
		if changed == sampleGoldenRecord {
			t.Fatalf("%s: mutation %q did not match the sample", name, m[0])
		}
		if got := digestOf(t, changed); got == base {
			t.Errorf("%s changed but the digest stayed %s", name, got)
		}
	}
}

// TestCanonicalRecordDigestIgnoresVolatile proves every committed exclusion is
// effective: changing a volatile field alone leaves the digest alone.
func TestCanonicalRecordDigestIgnoresVolatile(t *testing.T) {
	base := digestOf(t, sampleGoldenRecord)
	mutations := map[string][2]string{
		"at":             {`"at": "2026-12-08T17:53:14Z"`, `"at": "2026-12-08T18:00:00Z"`},
		"wall_ms":        {`"wall_ms": 5`, `"wall_ms": 5000`},
		"wall_ms_unread": {`"wall_ms_unread": "written inside the bubble"`, `"wall_ms_unread": "unread"`},
		"commit":         {`"commit": "abc1234"`, `"commit": "def5678"`},
		"toolchain":      {`"toolchain": "go1.27.4"`, `"toolchain": "go1.27.3"`},
		"tags":           {`"tags": "dstseam"`, `"tags": "dstseam,dstfault"`},
		"overlay":        {`"overlay": "deadbeefdead"`, `"overlay": "feedfacefeed"`},
		"run_dir":        {`"run_dir": "/home/user/out/workerpool/quiet/20261208T175314Z-s1"`, `"run_dir": "/tmp/other"`},
	}
	for name, m := range mutations {
		changed := strings.Replace(sampleGoldenRecord, m[0], m[1], 1)
		if changed == sampleGoldenRecord {
			t.Fatalf("%s: mutation %q did not match the sample", name, m[0])
		}
		if got := digestOf(t, changed); got != base {
			t.Errorf("%s is volatile but the digest changed from %s to %s", name, base, got)
		}
	}
}

// TestCanonicalRecordDigestIgnoresHostOnlyCounts proves the address-space total
// stays a diagnostic: the run's own unvirtualised syscalls are covered, but the
// host's mapping-alignment count is not pinned.
func TestCanonicalRecordDigestIgnoresHostOnlyCounts(t *testing.T) {
	base := digestOf(t, sampleGoldenRecord)
	changed := strings.Replace(sampleGoldenRecord, `"runtime_memory": 16709`, `"runtime_memory": 16655`, 1)
	if changed == sampleGoldenRecord {
		t.Fatal("the runtime_memory mutation did not match the sample")
	}
	if got := digestOf(t, changed); got != base {
		t.Errorf("runtime_memory is host-only but the digest changed from %s to %s", base, got)
	}
}

// TestCanonicalRecordDigestIgnoresKeyOrder proves the digest is over the
// record's meaning, not the file's formatting.
func TestCanonicalRecordDigestIgnoresKeyOrder(t *testing.T) {
	var v map[string]any
	if err := json.Unmarshal([]byte(sampleGoldenRecord), &v); err != nil {
		t.Fatal(err)
	}
	// encoding/json writes map keys in sorted order, which is the canonical
	// form; the same map decoded twice must hash the same.
	first := digestOf(t, sampleGoldenRecord)
	second, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if got := digestOf(t, string(second)); got != first {
		t.Errorf("canonical form hashed differently: %s vs %s", first, got)
	}
}

// TestCanonicalRecordDigestRejectsBadInput keeps the digest from silently
// covering a truncated or doubled file.
func TestCanonicalRecordDigestRejectsBadInput(t *testing.T) {
	if _, err := CanonicalRecordDigest([]byte(`{"bench":`)); err == nil {
		t.Error("truncated JSON was accepted")
	}
	if _, err := CanonicalRecordDigest([]byte(`{"bench":"a"}{"bench":"b"}`)); err == nil {
		t.Error("two JSON objects in one record were accepted")
	}
}

// compareRecordGoldens reports every record whose digest changed, every
// expected record that was not produced, and every produced record with no
// golden. It is a pure function so the failing directions can be tested.
func compareRecordGoldens(want, got map[string]string, regen string) []string {
	var keys []string
	for k := range want {
		keys = append(keys, k)
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		w, ok := want[key]
		g, have := got[key]
		switch {
		case !have:
			out = append(out, "record "+key+": no record was produced (golden "+w+"); restore the cell or run `"+regen+"`")
		case !ok:
			out = append(out, "record "+key+": no golden is committed for digest "+g+"; if this cell is intended, run `"+regen+"`")
		case w != g:
			out = append(out, "record "+key+" changed: got "+g+", golden "+w+"; if intended, run `"+regen+"` from the repository root and review the diff")
		}
	}
	return out
}

// TestRecordGoldenComparisonRejectsBothDirections is the record goldens
// check's failing control.
func TestRecordGoldenComparisonRejectsBothDirections(t *testing.T) {
	want := map[string]string{"workerpool/1/quiet/quiet": "aaaa"}
	got := map[string]string{"workerpool/1/quiet/quiet": "bbbb", "etcd/1/quiet/quiet": "cccc"}
	msgs := strings.Join(compareRecordGoldens(want, got, "make goldens"), "\n")
	if !strings.Contains(msgs, "workerpool/1/quiet/quiet changed") {
		t.Errorf("comparison missed the changed digest:\n%s", msgs)
	}
	if !strings.Contains(msgs, "etcd/1/quiet/quiet: no golden") {
		t.Errorf("comparison missed the new record:\n%s", msgs)
	}
	if !strings.Contains(msgs, "make goldens") {
		t.Errorf("failure message does not name the regeneration command:\n%s", msgs)
	}

	msgs = strings.Join(compareRecordGoldens(want, map[string]string{}, "make goldens"), "\n")
	if !strings.Contains(msgs, "no record was produced") {
		t.Errorf("comparison missed a missing record:\n%s", msgs)
	}

	if msgs := compareRecordGoldens(want, want, "make goldens"); len(msgs) != 0 {
		t.Errorf("comparison rejected identical tables: %v", msgs)
	}
}

// TestCanonicalRecordDigestExcludesNamedPaths proves an extra exclusion is
// effective and that the default digest still covers the field. The temporal
// reference uses this for the raw-syscall counts: its munmap count moves
// between runs, so pinning it would make the reference flaky.
func TestCanonicalRecordDigestExcludesNamedPaths(t *testing.T) {
	withSyscalls := `{"bench":"temporal","seed":1,"outcome":"ran","syscalls":{"unknown":1,"by_number":[{"nr":11,"count":23144}]}}`
	without := `{"bench":"temporal","seed":1,"outcome":"ran"}`
	plain, err := CanonicalRecordDigest([]byte(withSyscalls))
	if err != nil {
		t.Fatal(err)
	}
	if plain == digestOf(t, without) {
		t.Fatal("the default digest already ignored syscalls")
	}
	excluded, err := CanonicalRecordDigestExcluding([]byte(withSyscalls), []string{"syscalls"})
	if err != nil {
		t.Fatal(err)
	}
	if want := digestOf(t, without); excluded != want {
		t.Fatalf("digest excluding syscalls = %s, want %s", excluded, want)
	}
}
