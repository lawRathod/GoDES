package godes

import (
	"strings"
	"testing"
)

func TestChildArgs(t *testing.T) {
	got := strings.Join(childArgs([]string{
		"-test.v=true",
		"-test.run=^TestX$/^seed=1$",
		"-test.count=5",
		"-test.timeout=2m",
		"-test.testlogfile=/tmp/log",
		"-test.coverprofile=/tmp/c.out",
	}, "^TestX$/^seed=2$"), " ")
	want := "-test.v=true -test.timeout=2m -test.run=^TestX$/^seed=2$ -test.count=1"
	if got != want {
		t.Fatalf("childArgs = %q, want %q", got, want)
	}
}

func TestRunPatternQuotesEveryComponent(t *testing.T) {
	got := runPattern("TestX/case.one/seed=2")
	want := `^TestX$/^case\.one$/^seed=2$`
	if got != want {
		t.Fatalf("runPattern = %q, want %q", got, want)
	}
}

func TestMarkerPathTakesTheLastRecord(t *testing.T) {
	out := "noise\nGODESRECORD /tmp/a/record.json\nmore\n  GODESRECORD /tmp/b/record.json  \n"
	if got := markerPath(out); got != "/tmp/b/record.json" {
		t.Fatalf("markerPath = %q, want the last announced record", got)
	}
	if got := markerPath("no marker"); got != "" {
		t.Fatalf("markerPath without a marker = %q, want empty", got)
	}
}

func TestReplayCommandIsPasteable(t *testing.T) {
	got := "go tool godes replay " + shellQuote("/tmp/a dir/record.json")
	want := `go tool godes replay '/tmp/a dir/record.json'`
	if got != want {
		t.Fatalf("replay command = %q, want %q", got, want)
	}
}
