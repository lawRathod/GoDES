package runner

import (
	"testing"
	"time"
)

// TestDriveReturnsNormally covers the happy path: a run that returns leaves the
// bubble cleanly and reports no wedge.
func TestDriveReturnsNormally(t *testing.T) {
	ran := false
	wedged := Drive(t, Options{Name: "ok", Budget: time.Minute}, func(*testing.T) error {
		ran = true
		return nil
	})
	if !ran {
		t.Fatal("run was not called")
	}
	if wedged {
		t.Fatal("healthy run reported wedged")
	}
}

func TestDriveRecoversDeadlock(t *testing.T) {
	stalled := false
	wedged := Drive(t, Options{
		Name:    "deadlock",
		Budget:  time.Minute,
		OnStall: func() { stalled = true },
	}, func(*testing.T) error {
		select {} // durable block: only the bubble could ever unblock it
	})
	if !wedged {
		t.Fatal("durable block was not recovered as a wedge")
	}
	if !stalled {
		t.Fatal("stall hook was not notified")
	}
}

// TestDriveNilCallbacksAreSafe verifies the runner does not require the
// per-project callbacks: a run with no stall hook or reporter is still a run.
func TestDriveNilCallbacksAreSafe(t *testing.T) {
	wedged := Drive(t, Options{Name: "bare", Budget: time.Minute}, func(*testing.T) error {
		return nil
	})
	if wedged {
		t.Fatal("healthy bare run reported wedged")
	}
}
