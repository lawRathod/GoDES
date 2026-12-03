package etcd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func verdictTokens(vs []runner.Verdict) string {
	var out []string
	for _, v := range vs {
		out = append(out, fmt.Sprintf("%s=%s", v.Name, v.State))
	}
	return strings.Join(out, " ")
}

// pct is nearest-rank on a copy, in virtual milliseconds.
func pct(xs []int64, p int) int64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]int64(nil), xs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	i := (len(sorted)*p + 99) / 100
	if i < 1 {
		i = 1
	}
	return sorted[i-1]
}
