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

func TestRerunCommandIsPasteable(t *testing.T) {
	tests := []struct{ name, want string }{
		{"TestX/seed=3", `go tool godes test . -run '^TestX$/^seed=3$' -seed 3`},
		{"TestX/case.one/seed=3", `go tool godes test . -run '^TestX$/^case\.one$/^seed=3$' -seed 3`},
	}
	for _, tt := range tests {
		if got := rerunCommand(tt.name, 3); got != tt.want {
			t.Errorf("rerunCommand(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}
