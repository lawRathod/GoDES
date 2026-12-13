package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// VolatileField is one record field a golden digest must not depend on. Each
// entry is stated here, with the reason it is volatile, rather than inferred,
// because a digest that silently ignored "whatever varied" would pin nothing.
type VolatileField struct {
	// Path is a dot-separated JSON path. A top-level field is just its name.
	Path string
	// Why says what changes it and why that is not behaviour.
	Why string
}

// volatileRecordFields is the whole exclusion list for the record goldens. A
// field belongs here only when its value names the machine, the moment, the
// build or a launch guard that did not reach the run, never a world selector
// or a measurement.
var volatileRecordFields = []VolatileField{
	{Path: "at", Why: "wall-clock timestamp of the run's start"},
	{Path: "wall_ms", Why: "wall-clock duration; it depends on host load"},
	{Path: "wall_ms_unread", Why: "a wall-clock note written when the run failed before the clock could be read"},
	{Path: "commit", Why: "git build ID; it changes with every commit"},
	{Path: "toolchain", Why: "compiler build ID; CI records the golden on the primary, and both supported toolchains must agree"},
	{Path: "tags", Why: "build tags; build identity, not run behaviour"},
	{Path: "overlay", Why: "hash of the generated overlay; it changes when the overlay is regenerated even when behaviour does not"},
	{Path: "run_dir", Why: "host path of the run directory; the field is not serialised today, and listing it keeps it out if it ever is"},
	{Path: "dirty", Why: "worktree state; a golden is recorded from whatever tree runs it, and replay refuses a dirty row anyway"},
	{Path: "inputs.dir", Why: "absolute host path of the command that wrote the row"},
	{Path: "inputs.package_dir", Why: "absolute host path of the package the test process ran in"},
	{Path: "inputs.test_timeout", Why: "go test's wall-clock guard; replay restores it, but a run that finished before it has the same behaviour for every value, so it is not a world selector"},
	{Path: "inputs.trace", Why: "schedule-trace digest; park sites are caller PCs, so it moves with the binary's layout and is replay's evidence, not a behaviour golden"},
	{Path: "inputs.launch", Why: "canonical command vector; the checkout root is normalised, but the host PATH and cwd are part of the launch, not the run's world"},
	{Path: "inputs.binary", Why: "content hash of the test binary; a rebuild changes it even when the run's checks do not"},
}

// hostOnlyRecordFields are observations that describe the machine, not the
// run. They stay in record.json for diagnosis, but the canonical digest leaves
// them out: pinning them would pin the host, not the behaviour under test.
// This is separate from volatileRecordFields, which names fields the moment or
// the build changes; a field here is a real count the seam reports on purpose.
var hostOnlyRecordFields = []VolatileField{
	{
		Path: "syscalls.runtime_memory",
		Why:  "address-space management calls (mmap, munmap, ...); an allocator trims its own mapping alignment, so the call count follows the address the host kernel returned, not a decision the run made",
	},
}

// VolatileRecordFields returns the committed exclusion list for the record
// goldens. The list is copied so a caller cannot change what the digest covers.
func VolatileRecordFields() []VolatileField {
	return append([]VolatileField(nil), volatileRecordFields...)
}

// CanonicalRecordDigest hashes one record.json's meaning: every field it
// carries, including checks, details, regime, series and measurements, minus
// the committed volatile and host-only fields. Keys are ordered by
// encoding/json's map marshalling, so formatting and key order in the file do
// not matter.
func CanonicalRecordDigest(data []byte) (string, error) {
	return CanonicalRecordDigestExcluding(data, nil)
}

// CanonicalRecordDigestExcluding is CanonicalRecordDigest with additional
// top-level paths a caller's reference cannot pin. A reference that names one
// must say why in its own note; the global volatile list stays the same for
// every table.
func CanonicalRecordDigestExcluding(data []byte, exclude []string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("decoding record: %w", err)
	}
	if err := onlyEOF(dec); err != nil {
		return "", err
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return "", fmt.Errorf("record is a %T, want a JSON object", doc)
	}
	for _, f := range volatileRecordFields {
		deletePath(obj, f.Path)
	}
	for _, f := range hostOnlyRecordFields {
		deletePath(obj, f.Path)
	}
	for _, path := range exclude {
		deletePath(obj, path)
	}
	canonical, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("canonicalising record: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:8]), nil
}

// onlyEOF rejects trailing JSON values: a file with two records in it is not a
// record, and hashing only the first would hide the second.
func onlyEOF(dec *json.Decoder) error {
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("record has trailing JSON after its object")
		}
		return fmt.Errorf("decoding record: %w", err)
	}
	return nil
}

// deletePath removes a dot-separated field. A missing path is not an error:
// run_dir, for example, is not serialised today.
func deletePath(obj map[string]any, path string) {
	parts := strings.Split(path, ".")
	for i, part := range parts {
		if i == len(parts)-1 {
			delete(obj, part)
			return
		}
		next, ok := obj[part].(map[string]any)
		if !ok {
			return
		}
		obj = next
	}
}
