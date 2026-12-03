//go:build dstseed && faultcheck

package overlaycheck

import (
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
)

// installFaults registers the machine-plane schedule for this process, once.
func installFaults(t *testing.T) {
	t.Helper()
	if err := installFaultsOnce(); err != nil {
		t.Fatal(err)
	}
}

var (
	faultsOnce sync.Once
	faultsErr  error
)

func installFaultsOnce() error {
	faultsOnce.Do(func() { faultsErr = installFaultsNow() })
	return faultsErr
}

func installFaultsNow() error {
	if os.Getenv("DSTFAULT_GO") != "" {
		s, err := faults.New(0, 0, faults.Fault{
			Site:  faults.SiteTimer,
			Kind:  faults.Delay,
			Rate:  1000,
			Scale: 500,
		})
		if err != nil {
			return err
		}
		ok, err := machine.Install(s)
		if err != nil {
			return err
		}
		if !ok {
			return errNoPatchedRuntime
		}
		return nil
	}
	if os.Getenv("DSTFAULT_IO") != "" {
		// The machine.io site: a 20ms delay on every operation (virtual, so it costs no wall
		// clock) and an injected failure on reads only.
		s, err := faults.New(0, 0,
			faults.Fault{Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: 20},
			faults.Fault{Site: faults.SiteIO, Kind: faults.Fail, Key: "read", Rate: 1000},
		)
		if err != nil {
			return err
		}
		ok, err := machine.InstallWith(s, machine.Options{
			Sleep: func(d core.SimTime) {
				time.Sleep(time.Duration(d.Int64()) * time.Millisecond)
			},
		})
		if err != nil {
			return err
		}
		if !ok {
			return errNoPatchedRuntime
		}
		return nil
	}
	if v := os.Getenv("DSTFAULT_SKEW"); v != "" {
		off, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("DSTFAULT_SKEW: %w", err)
		}
		s, err := faults.New(0, 0, faults.Fault{
			Site:   faults.SiteClock,
			Kind:   faults.Skew,
			Rate:   1000, // a magnitude: every event, by validation
			Offset: core.SimTime(off),
		})
		if err != nil {
			return err
		}
		ok, err := machine.Install(s)
		if err != nil {
			return err
		}
		if !ok {
			return errNoPatchedRuntime
		}
		return nil
	}
	ok, err := machine.InstallFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if !ok {
		return errNoPatchedRuntime
	}
	return nil
}

type noPatchedRuntime struct{}

func (noPatchedRuntime) Error() string {
	return "no patched runtime: build with -tags dstfault and the overlay"
}

var errNoPatchedRuntime = noPatchedRuntime{}
