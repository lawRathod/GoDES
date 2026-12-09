//go:build dstseed && faultcheck

package overlaycheck

import (
	"os"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
	"github.com/lawRathod/GoDES/seed"
)

// installSchedule arms a machine-plane schedule for one contract and disarms it
// afterwards. Every contract installs its own schedule, so tests do not depend
// on process-level env or on the order go test happens to run them in.
func installSchedule(t *testing.T, s *faults.Schedule) {
	t.Helper()
	if _, err := machine.Install(nil); err != nil {
		t.Fatalf("uninstall before install: %v", err)
	}
	if s == nil {
		t.Cleanup(func() { _, _ = machine.Install(nil) })
		return
	}
	ok, err := machine.Install(s)
	if err != nil {
		t.Fatalf("install schedule: %v", err)
	}
	if !ok {
		t.Fatal("install schedule: no patched runtime (build with -tags dstfault and the overlay)")
	}
	t.Cleanup(func() {
		_, _ = machine.Install(nil)
		dstFaultReset()
	})
}

// installIO arms the machine.io action with a virtual-time sleep, so an I/O
// delay costs bubble time rather than wall time.
func installIO(t *testing.T, fs ...faults.Fault) {
	t.Helper()
	s, err := faults.New(0, 0, fs...)
	if err != nil {
		t.Fatalf("build io schedule: %v", err)
	}
	if _, err := machine.Install(nil); err != nil {
		t.Fatalf("uninstall before io install: %v", err)
	}
	ok, err := machine.InstallWith(s, machine.Options{
		Sleep: func(d seed.SimTime) { time.Sleep(time.Duration(d.Int64()) * time.Millisecond) },
	})
	if err != nil {
		t.Fatalf("install io schedule: %v", err)
	}
	if !ok {
		t.Fatal("install io schedule: no patched runtime")
	}
	t.Cleanup(func() {
		_, _ = machine.Install(nil)
		dstFaultReset()
	})
}

func installFromEnv(t *testing.T) {
	t.Helper()
	ok, err := machine.InstallFromEnv(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("no patched runtime: build with -tags dstfault and the overlay")
	}
}

func magnitudeSchedule(t *testing.T, f faults.Fault) *faults.Schedule {
	t.Helper()
	s, err := faults.New(0, 0, f)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func faultSite(site faults.Site, kind faults.Kind) faults.Fault {
	return faults.Fault{Site: site, Kind: kind, Rate: 1000}
}
