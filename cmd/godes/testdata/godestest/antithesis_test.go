package sample

import (
	"testing"

	"example.com/godes-sample/third_party/antithesisstub"

	"github.com/lawRathod/GoDES"
)

// TestSDKSometimes is judged across its seeds: "once" holds on seed 2 only and passes, "never"
// is reached on every seed but never true, so the parent fails while every seed passes.
func TestSDKSometimes(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
		w.Node("client", godes.NodeOptions{}, func() {
			antithesisstub.Line(map[string]any{"antithesis_setup": map[string]any{"status": "complete"}})
			antithesisstub.Assert("Always", "always", "sdk always holds", true, true, nil)
			antithesisstub.Assert("Sometimes", "sometimes", "sdk once", true, w.Seed() == 2, nil)
			antithesisstub.Assert("Sometimes", "sometimes", "sdk never", true, false, nil)
			antithesisstub.Line(map[string]any{"sdk finished": map[string]any{"seed": w.Seed()}})
		})
	})
}

// TestSDKAlwaysFails fails its seed through a false Always.
func TestSDKAlwaysFails(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}}, func(w *godes.World) {
		w.Node("client", godes.NodeOptions{}, func() {
			antithesisstub.Assert("Always", "always", "sdk total covers sent", true, false,
				map[string]any{"left": 3, "right": 7})
		})
	})
}
