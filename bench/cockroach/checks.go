package cockroach

import (
	"fmt"
	"sort"

	"github.com/lawRathod/GoDES/runner"
)

// checkAckedRowsRead is the bench's invariant: every INSERT the server acknowledged reads back with
// the value it was written with. NA when nothing was acknowledged or the read-back never ran.
func checkAckedRowsRead(acked map[int]string, got map[int]string, readErr string) runner.Verdict {
	const name = "acked_rows_read_back"
	if len(acked) == 0 {
		return runner.Verdict{Name: name, State: runner.Na, Detail: "no INSERT was acknowledged"}
	}
	if readErr != "" {
		return runner.Verdict{Name: name, State: runner.Na, Detail: "read-back failed: " + readErr}
	}
	var missing, wrong []int
	for k, v := range acked {
		g, ok := got[k]
		switch {
		case !ok:
			missing = append(missing, k)
		case g != v:
			wrong = append(wrong, k)
		}
	}
	if len(missing)+len(wrong) == 0 {
		return runner.Verdict{Name: name, State: runner.Pass, Detail: fmt.Sprintf("%d/%d acknowledged rows read back", len(acked), len(acked))}
	}
	sort.Ints(missing)
	sort.Ints(wrong)
	return runner.Verdict{Name: name, State: runner.Fail,
		Detail: fmt.Sprintf("%d acknowledged rows missing %v, %d with a different value %v", len(missing), missing, len(wrong), wrong)}
}

// checkNoPhantomRows: the read-back holds no key the drive never wrote. NA when the read-back never
// ran.
func checkNoPhantomRows(offered int, got map[int]string, readErr string) runner.Verdict {
	const name = "no_phantom_rows"
	if readErr != "" || got == nil {
		return runner.Verdict{Name: name, State: runner.Na, Detail: "no read-back"}
	}
	var extra []int
	for k := range got {
		if k < 0 || k >= offered {
			extra = append(extra, k)
		}
	}
	if len(extra) == 0 {
		return runner.Verdict{Name: name, State: runner.Pass, Detail: fmt.Sprintf("%d rows, all offered", len(got))}
	}
	sort.Ints(extra)
	return runner.Verdict{Name: name, State: runner.Fail, Detail: fmt.Sprintf("rows never written: %v", extra)}
}
