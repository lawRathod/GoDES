// Package antithesisstub stands in for the Antithesis Go SDK's local output, so the sample
// module exercises GoDES's capture without a third-party module. Like the SDK, it opens the
// file ANTITHESIS_SDK_LOCAL_OUTPUT names during package init, append-only, and writes one JSON
// object per line. It sits under third_party because it plays a dependency: a dependency's own
// environment read is outside the rule that a test reads through godes.Getenv.
package antithesisstub

import (
	"encoding/json"
	"os"
)

var out *os.File

func init() {
	if path, ok := os.LookupEnv("ANTITHESIS_SDK_LOCAL_OUTPUT"); ok && path != "" {
		out, _ = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	}
}

// Line writes one SDK line.
func Line(v map[string]any) {
	if out == nil {
		return
	}
	b, _ := json.Marshal(v)
	_, _ = out.Write(append(b, '\n'))
}

// Assert writes one antithesis_assert line.
func Assert(display, assertType, id string, mustHit, cond bool, details map[string]any) {
	Line(map[string]any{"antithesis_assert": map[string]any{
		"hit": true, "must_hit": mustHit, "assert_type": assertType, "display_type": display,
		"message": id, "id": id, "condition": cond, "details": details,
		"location": map[string]any{"file": "antithesis_test.go", "begin_line": 1},
	}})
}
