package cockroach

import (
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

func TestCheckAckedRowsRead(t *testing.T) {
	acked := map[int]string{0: "a", 1: "b", 2: "c"}
	for _, tc := range []struct {
		name    string
		acked   map[int]string
		got     map[int]string
		readErr string
		want    runner.State
	}{
		{"all present", acked, map[int]string{0: "a", 1: "b", 2: "c", 3: "unacked"}, "", runner.Pass},
		{"lost acknowledged row", acked, map[int]string{0: "a", 2: "c"}, "", runner.Fail},
		{"value changed", acked, map[int]string{0: "a", 1: "x", 2: "c"}, "", runner.Fail},
		{"nothing acknowledged", nil, map[int]string{}, "", runner.Na},
		{"read failed", acked, nil, "connection reset", runner.Na},
	} {
		if got := checkAckedRowsRead(tc.acked, tc.got, tc.readErr); got.State != tc.want {
			t.Errorf("%s: %v (%s), want %v", tc.name, got.State, got.Detail, tc.want)
		}
	}
}

func TestCheckNoPhantomRows(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  map[int]string
		want runner.State
	}{
		{"within offered", map[int]string{0: "a", 4: "e"}, runner.Pass},
		{"key past offered", map[int]string{0: "a", 5: "f"}, runner.Fail},
		{"negative key", map[int]string{-1: "z"}, runner.Fail},
		{"no read-back", nil, runner.Na},
	} {
		if got := checkNoPhantomRows(5, tc.got, ""); got.State != tc.want {
			t.Errorf("%s: %v (%s), want %v", tc.name, got.State, got.Detail, tc.want)
		}
	}
}
