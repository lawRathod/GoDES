//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"
)

// bubbleHistorySink keeps the pre-bubble objects live.
var bubbleHistorySink []any

// TestChildBubbleHistory is the child half of the bubble-address contract. It
// allocates a pre-bubble history, then allocates from small, large and >1 MiB
// classes inside a bubble. The addresses are the observation.
func TestChildBubbleHistory(t *testing.T) {
	h := os.Getenv("OVERLAY_CHILD_HISTORY")
	if h == "" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	n, err := strconv.Atoi(h)
	if err != nil {
		t.Fatalf("history %q: %v", h, err)
	}
	pre := make([]any, n)
	for i := range pre {
		if i%2 == 0 {
			v := new(int)
			*v = i
			pre[i] = v
		} else {
			pre[i] = make([]byte, 8+(i%32)*8)
		}
	}
	bubbleHistorySink = pre
	runtime.KeepAlive(pre)
	runtime.GC()

	var addrs []uintptr
	var keep []any
	synctest.Test(t, func(t *testing.T) {
		runtime.GC()
		for _, sz := range []int{8, 16, 24, 32, 48, 64, 96, 128, 256, 512, 1024, 2048, 4096} {
			ptrs := new([2]*int)
			ptrs[0] = new(int)
			ptrs[1] = new(int)
			noscan := make([]byte, sz)
			noscan[0], noscan[sz-1] = 1, 2
			addrs = append(addrs, uintptr(unsafe.Pointer(ptrs)), uintptr(unsafe.Pointer(&noscan[0])))
			keep = append(keep, ptrs, noscan)
		}
		for _, sz := range []int{32 << 10, 1 << 20, 2 << 20} {
			b := make([]byte, sz)
			b[0], b[sz-1] = 1, 2
			addrs = append(addrs, uintptr(unsafe.Pointer(&b[0])))
			keep = append(keep, b)
		}
		// Drop the objects and collect them. The sweeper must return their
		// spans to the bubble lists, not to the host heap.
		all := append([]uintptr(nil), addrs...)
		keep = nil
		runtime.GC()
		addrs = all
		for _, sz := range []int{8, 64, 4096} {
			b := make([]byte, sz)
			b[0] = 1
			addrs = append(addrs, uintptr(unsafe.Pointer(&b[0])))
			keep = append(keep, b)
		}
	})
	used, freed := dstBubbleSpanProbe()
	fmt.Printf("HIST %d USED %d FREED %d", n, used, freed)
	for _, a := range addrs {
		fmt.Printf(" %x", a)
	}
	fmt.Println()
}

// TestChildBubbleSequence runs two bubbles in one process. The first bubble's
// objects are unreachable when it ends, so the second must start at the same
// arena offset.
func TestChildBubbleSequence(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_SEQUENCE") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	var seqSink any
	alloc := func() uintptr {
		p := new([4096]byte)
		p[0] = 1
		seqSink = p
		return uintptr(unsafe.Pointer(p))
	}
	var first, second uintptr
	synctest.Test(t, func(t *testing.T) { first = alloc() })
	seqSink = nil
	_ = seqSink
	runtime.GC()
	synctest.Test(t, func(t *testing.T) { second = alloc() })
	used, freed := dstBubbleSpanProbe()
	fmt.Printf("SEQ %x %x USED %d FREED %d\n", first, second, used, freed)
}

// TestContractBubbleSequence proves sequential bubbles return to the same
// arena state when the previous bubble left no live object.
func TestContractBubbleSequence(t *testing.T) {
	declareContract(t, "hooks/runtime/synctest.hook:26", "hooks/runtime/mgc.hook:18")
	out := mustChild(t, "TestChildBubbleSequence", map[string]string{
		"OVERLAY_CHILD_SEQUENCE": "1",
		"DSTSEED":                "1",
		"GOMAXPROCS":             "1",
		"GODEBUG":                "asyncpreemptoff=1",
	}, 60*time.Second)
	f := strings.Fields(field(t, out, "SEQ"))
	if len(f) != 6 {
		t.Fatalf("sequence probe = %q, want two addresses, used and freed", f)
	}
	if f[0] != f[1] {
		t.Fatalf("sequential bubbles allocated at %s and %s: the second did not return to the known arena state", f[0], f[1])
	}
}

// TestContractBubbleHistory proves the bubble's first allocations do not
// depend on what the process allocated before the bubble. The broad history
// also covers large objects, forced GCs, and repeated GC under a small GOGC.
func TestContractBubbleHistory(t *testing.T) {
	declareContract(t, "hooks/runtime/synctest.hook:26", "hooks/runtime/malloc.hook:12", "hooks/runtime/mheap.hook:6",
		"hooks/runtime/mheap.hook:209", "hooks/runtime/mheap.hook:212",
		"hooks/runtime/mcentral.hook:7", "hooks/runtime/mcentral.hook:10",
		"hooks/runtime/mcache.hook:7", "hooks/runtime/mcache.hook:10",
		"hooks/runtime/mcache.hook:15", "hooks/runtime/mcache.hook:18",
		"hooks/runtime/mcache.hook:21", "hooks/runtime/mcache.hook:24",
		"hooks/runtime/mgcsweep.hook:7", "hooks/runtime/mgcsweep.hook:57",
		"hooks/runtime/mgcsweep.hook:63", "hooks/runtime/mgcsweep.hook:76", "hooks/runtime/mgc.hook:18")

	child := func(history string, env map[string]string) string {
		t.Helper()
		e := map[string]string{
			"OVERLAY_CHILD_HISTORY": history,
			"DSTSEED":               "1",
			"GOMAXPROCS":            "1",
			"GODEBUG":               "asyncpreemptoff=1",
		}
		for k, v := range env {
			e[k] = v
		}
		return mustChild(t, "TestChildBubbleHistory", e, 60*time.Second)
	}
	isNumber := func(s string) bool {
		_, err := strconv.Atoi(s)
		return err == nil
	}
	addrs := func(line string) string {
		f := strings.Fields(line)
		i := 0
		for i < len(f) && (f[i] == "HIST" || f[i] == "USED" || f[i] == "FREED" || isNumber(f[i])) {
			i++
		}
		return strings.Join(f[i:], " ")
	}
	base := addrs(field(t, child("0", nil), "HIST"))
	for _, n := range []string{"1", "2", "3", "4", "8", "16", "32"} {
		got := addrs(field(t, child(n, nil), "HIST"))
		if got != base {
			t.Fatalf("a %s-object pre-bubble history moved the bubble's allocations:\n  history 0: %s\n  history %s: %s", n, base, n, got)
		}
	}
	for _, env := range []map[string]string{
		{"GOGC": "1"},
		{"GOGC": "off"},
		{"GOMEMLIMIT": "256MiB"},
	} {
		got := addrs(field(t, child("8", env), "HIST"))
		if got != base {
			t.Fatalf("GC setting %v moved the bubble's allocations:\n  baseline: %s\n  setting:  %s", env, base, got)
		}
	}
}
