//go:build dstseed

package overlaycheck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/lawRathod/GoDES/runner"
)

// The pointer-identity table has a fixed capacity. When it fills, correctness
// survives because the map falls back to the address, but the determinism
// claim does not: that key's order is no longer a function of the seed. The
// test-only limit knob makes the overflow path reachable without allocating a
// million live pointers; the runner must count it, write it to record.json and
// add the failing pointer_identity_overflow check.

//go:linkname dstPtrSetLimit runtime.dstPtrSetLimit
func dstPtrSetLimit(n uint32)

//go:linkname dstPtrStats runtime.dstPtrStats
func dstPtrStats() (limit, used, overflow uint64)

//go:linkname dstPtrOverflowReset runtime.dstPtrOverflowReset
func dstPtrOverflowReset()

//go:linkname dstPtrHash runtime.dstPtrHash
func dstPtrHash(p, seed uintptr) (uintptr, bool)

// TestChildPointerIdentityOverflow runs one tiny bench with an eight-slot
// identity table and hashes 32 fresh pointers, so the table must overflow. The
// runner's failing check makes this child exit non-zero; the parent reads the
// record it still wrote.
func TestChildPointerIdentityOverflow(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_PTROVERFLOW") != "1" {
		t.Skip("child probe")
	}
	dstPtrSetLimit(8)
	dstPtrOverflowReset()
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "ptroverflow",
		Seeds:  []int64{1},
		Budget: 20 * time.Second,
		Build:  func(*testing.T, runner.Env) (*struct{}, error) { return &struct{}{}, nil },
		Drive: func(*testing.T, *struct{}) error {
			objs := make([]*ptrMapObj, 32)
			for i := range objs {
				objs[i] = &ptrMapObj{index: i}
			}
			for _, o := range objs {
				if _, ok := dstPtrHash(uintptr(unsafe.Pointer(o)), 1); !ok {
					t.Fatalf("pointer hash fell back to stock: the seam is off")
				}
			}
			return nil
		},
	})
}

// TestContractPointerIdentityOverflow proves the loud failure: with a tiny
// table, record.json carries the pointer block (limit, used, overflow), the run
// gets the failing pointer_identity_overflow check, and the log's SEAMPTR line
// states the count. The child is expected to fail; its record is the evidence.
func TestContractPointerIdentityOverflow(t *testing.T) {
	declareContract(t,
		"hooks/internal/runtime/maps/map.hook:2",
		"hooks/internal/runtime/maps/map.hook:4",
		"hooks/internal/runtime/maps/runtime.hook:2",
		"hooks/internal/runtime/maps/runtime_fast64.hook:2",
		"hooks/internal/runtime/maps/runtime_fast64.hook:10",
		"hooks/internal/runtime/maps/table.hook:2",
		"hooks/internal/runtime/maps/table.hook:4",
		"hooks/runtime/alg.hook:2",
	)

	root := t.TempDir()
	out, err := runTestBinary(t, "TestChildPointerIdentityOverflow", map[string]string{
		"OVERLAY_CHILD_PTROVERFLOW": "1",
		"DST_RECORD":                root,
		"DSTSEED":                   "1",
		"GOMAXPROCS":                "1",
		"GODEBUG":                   "asyncpreemptoff=1",
	}, 90*time.Second)
	if err == nil {
		t.Fatalf("an overflowing run did not fail; output:\n%s", out)
	}
	if !strings.Contains(out, "SEAMPTR overflow=") {
		t.Fatalf("overflow run printed no SEAMPTR line:\n%s", out)
	}
	if !strings.Contains(out, "pointer_identity_overflow") || !strings.Contains(out, "fail:1") {
		t.Fatalf("overflow run printed no failing pointer_identity_overflow check:\n%s", out)
	}

	var path string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr == nil && !info.IsDir() && info.Name() == "record.json" {
			path = p
		}
		return nil
	})
	if path == "" {
		t.Fatalf("overflow run left no record.json under %s:\n%s", root, out)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var rec struct {
		Pointer *struct {
			Limit    uint64 `json:"limit"`
			Used     uint64 `json:"used"`
			Overflow uint64 `json:"overflow"`
		} `json:"pointer"`
		Checks []struct {
			Name   string `json:"name"`
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if rec.Pointer == nil {
		t.Fatalf("record has no pointer block:\n%s", raw)
	}
	if rec.Pointer.Limit != 8 || rec.Pointer.Overflow == 0 {
		t.Fatalf("pointer block = %+v, want limit=8 and overflow>0", *rec.Pointer)
	}
	if !strings.Contains(out, fmt.Sprintf("SEAMPTR overflow=%d limit=%d used=%d",
		rec.Pointer.Overflow, rec.Pointer.Limit, rec.Pointer.Used)) {
		t.Fatalf("SEAMPTR line does not state the record's count (%+v):\n%s", *rec.Pointer, out)
	}
	for _, c := range rec.Checks {
		if c.Name != "pointer_identity_overflow" {
			continue
		}
		if c.State != "FAIL" {
			t.Fatalf("pointer_identity_overflow state = %q, want FAIL", c.State)
		}
		if !strings.Contains(c.Detail, strconv.FormatUint(rec.Pointer.Overflow, 10)) {
			t.Fatalf("check detail %q does not name the overflow count %d", c.Detail, rec.Pointer.Overflow)
		}
		return
	}
	t.Fatalf("record has no pointer_identity_overflow check:\n%s", raw)
}
