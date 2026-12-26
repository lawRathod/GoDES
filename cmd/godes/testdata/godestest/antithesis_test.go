package sample

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/lawRathod/GoDES"
)

// sdkOut stands in for the Antithesis Go SDK's local output: the SDK opens the file
// ANTITHESIS_SDK_LOCAL_OUTPUT names during package init, append-only, and writes one JSON
// object per line. Doing the same here exercises GoDES's capture without a third-party module.
var sdkOut *os.File

func init() {
	if path := os.Getenv("ANTITHESIS_SDK_LOCAL_OUTPUT"); path != "" {
		sdkOut, _ = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	}
}

func sdkLine(v map[string]any) {
	if sdkOut == nil {
		return
	}
	b, _ := json.Marshal(v)
	_, _ = sdkOut.Write(append(b, '\n'))
}

func sdkAssert(display, assertType, id string, mustHit, cond bool, details map[string]any) {
	sdkLine(map[string]any{"antithesis_assert": map[string]any{
		"hit": true, "must_hit": mustHit, "assert_type": assertType, "display_type": display,
		"message": id, "id": id, "condition": cond, "details": details,
		"location": map[string]any{"file": "antithesis_test.go", "begin_line": 1},
	}})
}

// TestSDKSometimes is judged across its seeds: "once" holds on seed 2 only and passes, "never"
// is reached on every seed but never true, so the parent fails while every seed passes.
func TestSDKSometimes(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
		w.Node("client", godes.NodeOptions{}, func() {
			sdkLine(map[string]any{"antithesis_setup": map[string]any{"status": "complete"}})
			sdkAssert("Always", "always", "sdk always holds", true, true, nil)
			sdkAssert("Sometimes", "sometimes", "sdk once", true, w.Seed() == 2, nil)
			sdkAssert("Sometimes", "sometimes", "sdk never", true, false, nil)
			sdkLine(map[string]any{"sdk finished": map[string]any{"seed": w.Seed()}})
		})
	})
}

// TestSDKAlwaysFails fails its seed through a false Always.
func TestSDKAlwaysFails(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}}, func(w *godes.World) {
		w.Node("client", godes.NodeOptions{}, func() {
			sdkAssert("Always", "always", "sdk total covers sent", true, false,
				map[string]any{"left": 3, "right": 7})
		})
	})
}
