package temporal

import (
	"testing"

	metricstest "go.temporal.io/server/common/metrics/metricstest"
)

func TestGaugeLevelSumsWhatEmitted(t *testing.T) {
	rec := func(partition string, v any) *metricstest.CapturedRecording {
		return &metricstest.CapturedRecording{
			Value: v,
			Tags:  map[string]string{"taskqueue": "temporal", "partition": partition, "task_priority": "2"},
		}
	}
	var g gaugeRead

	// First sample: three partitions appear, one of them twice (a level, emitted then re-emitted).
	recs := []*metricstest.CapturedRecording{rec("0", 3), rec("1", 5), rec("0", 4)}
	if got, live := g.level(recs); !live || got != 9 {
		t.Fatalf("first sample: level=%.0f live=%v, want 9 and live (3 partitions summed, 0 re-read as 4)", got, live)
	}

	// Second sample: only partition 1 emitted again, and it emptied.
	recs = append(recs, rec("1", 0))
	if got, live := g.level(recs); !live || got != 0 {
		t.Fatalf("second sample: level=%.0f live=%v, want 0 and live (partition 1 emptied, 0 and 2 are silent)",
			got, live)
	}

	// Third sample: nothing new at all. The reader must say so rather than invent a level -- the
	// caller then carries the last observation forward instead of reading a fresh zero.
	if got, live := g.level(recs); live {
		t.Fatalf("third sample: live=true with level=%.0f, want silent (no new record)", got)
	}

	// Fourth sample: partition 2 speaks while partition 0 stays silent, so 0's stale 4 is excluded and
	// the level is partition 1's 0 plus partition 2's 7.
	recs = append(recs, rec("2", 7))
	if got, live := g.level(recs); !live || got != 7 {
		t.Fatalf("fourth sample: level=%.0f live=%v, want 7 and live (2=7 and 1=0 live, 0 silent)", got, live)
	}
}
