package runner

import (
	"fmt"
	"strconv"
	"strings"
)

// BranchEnv names a run's branch path. It is a DST_* world knob, so the
// closed launch environment passes it, the record captures it in inputs.env
// and the launch digest, and godes replay restores it with the rest.
const BranchEnv = "DST_BRANCH"

// BranchCap is the longest branch path the runtime keeps.
const BranchCap = 16

// BranchPoint is one moment on a branch path: once the trace has recorded At
// events, Salt is folded into every later decision. The first At events are
// exactly the parent's.
type BranchPoint struct {
	At   uint64
	Salt uint64
}

// ParseBranch reads a DST_BRANCH value: comma-separated AT:SALT points, AT a
// decimal event count and SALT 16 hex digits, AT strictly increasing and
// non-zero. The empty string is no branch.
func ParseBranch(s string) ([]BranchPoint, error) {
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	if len(parts) > BranchCap {
		return nil, fmt.Errorf("%s has %d points; the runtime keeps at most %d", BranchEnv, len(parts), BranchCap)
	}
	out := make([]BranchPoint, 0, len(parts))
	for _, p := range parts {
		at, salt, ok := strings.Cut(p, ":")
		if !ok {
			return nil, fmt.Errorf("%s point %q is not AT:SALT", BranchEnv, p)
		}
		n, err := strconv.ParseUint(at, 10, 64)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("%s point %q: AT must be a positive decimal event count", BranchEnv, p)
		}
		if len(salt) != 16 {
			return nil, fmt.Errorf("%s point %q: SALT must be 16 hex digits", BranchEnv, p)
		}
		v, err := strconv.ParseUint(salt, 16, 64)
		if err != nil {
			return nil, fmt.Errorf("%s point %q: SALT must be 16 hex digits", BranchEnv, p)
		}
		if len(out) > 0 && n <= out[len(out)-1].At {
			return nil, fmt.Errorf("%s points must be strictly increasing: %d follows %d", BranchEnv, n, out[len(out)-1].At)
		}
		out = append(out, BranchPoint{At: n, Salt: v})
	}
	return out, nil
}

// FormatBranch is ParseBranch's inverse. A salt is always 16 digits, so two
// branches of one path and length have environments of the same size.
func FormatBranch(path []BranchPoint) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = fmt.Sprintf("%d:%016x", p.At, p.Salt)
	}
	return strings.Join(parts, ",")
}
