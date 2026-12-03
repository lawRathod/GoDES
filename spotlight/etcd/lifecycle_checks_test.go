package etcd

import (
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestLifecycleRelatchCheckIsNaOffThe2MiBQuota(t *testing.T) {
	s := &System{life: &lifecycleState{quota: 8 << 20, relatchAtMs: 375, steps: []lifeStep{{}}}}
	v := s.LifecycleChecks()[0]
	if v.State != runner.Na || v.Detail != "window defined for the 2 MiB quota only" {
		t.Fatalf("8 MiB: got %v %q", v.State, v.Detail)
	}
	s.life.quota = 2 << 20
	s.life.relatchAtMs = 375
	v = s.LifecycleChecks()[0]
	if v.State != runner.Pass {
		t.Fatalf("2 MiB: got %v %q", v.State, v.Detail)
	}
}
