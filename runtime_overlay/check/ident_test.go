//go:build dstseed

package overlaycheck

import (
	"fmt"
	"sort"
	"testing"
	"testing/synctest"
)

func TestIdentityAndLeaks(t *testing.T) {
	setGOMAX(t)

	dstIdentReset()
	dstIdentEnable(1)
	defer dstIdentEnable(0)

	const leaks = 3
	dstSetSeed(42)

	type key struct{ spawnPC, blockPC uintptr }
	type sample struct {
		groups map[key]int
		total  int
	}

	var (
		helperActor uint64
		first       sample
		second      sample
		tableLive   uint64
		overflowed  uint64
	)

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		transient := make(chan struct{})
		stop := make(chan struct{})
		ready := make(chan struct{})
		go func() {
			dstSetSeed(0x5eed)
			helperActor = dstActor()
			go func() { <-transient }() // transient: freed on exit, must not leak
			for i := 0; i < leaks; i++ {
				go func() { <-stop }() // survivors: share one spawn site
			}
			close(ready)
		}()
		<-ready
		synctest.Wait()

		take := func() sample {
			s := sample{groups: map[key]int{}}
			for i := uint32(0); i < dstIdentCapN(); i++ {
				_, parent, spawnPC, blockPC, live := dstIdentAt(i)
				if live == 0 || parent != helperActor {
					continue
				}
				s.groups[key{spawnPC, blockPC}]++
				s.total++
			}
			return s
		}

		first = take()
		tableLive = dstIdentLiveN()
		overflowed = dstIdentOverflow()

		close(transient) // the transient wakes, exits, and its entry is freed
		synctest.Wait()
		second = take()

		close(stop) // release the survivors so the bubble can finish
	})

	fmt.Printf("IDENT first_live=%d after_exit_live=%d table_live=%d overflow=%d\n",
		first.total, second.total, tableLive, overflowed)
	for _, name := range []string{"sample1", "sample2"} {
		s := first
		if name == "sample2" {
			s = second
		}
		ks := make([]key, 0, len(s.groups))
		for k := range s.groups {
			ks = append(ks, k)
		}
		sort.Slice(ks, func(i, j int) bool {
			if ks[i].spawnPC != ks[j].spawnPC {
				return ks[i].spawnPC < ks[j].spawnPC
			}
			return ks[i].blockPC < ks[j].blockPC
		})
		for _, k := range ks {
			fmt.Printf("LEAK %s parent=%d spawn=%#x block=%#x live=%d\n",
				name, helperActor, k.spawnPC, k.blockPC, s.groups[k])
		}
	}

	if overflowed != 0 {
		t.Errorf("identity table overflowed: %d", overflowed)
	}
	// Sample 1: transient + survivors, all parented by the helper.
	if first.total != leaks+1 {
		t.Errorf("sample1: want %d entries (1 transient + %d survivors), got %d", leaks+1, leaks, first.total)
	}
	// Sample 2 after the transient exits: only the survivors, at one shared site
	// with a real blocking site. This is the leak-by-spawn-site report.
	if second.total != leaks {
		t.Errorf("after a goroutine exited, want %d survivors, got %d", leaks, second.total)
	}
	if len(second.groups) != 1 {
		t.Errorf("want one spawn site among survivors, got %d", len(second.groups))
	}
	for k, n := range second.groups {
		if n != leaks {
			t.Errorf("spawn site %#x: want %d survivors, got %d", k.spawnPC, leaks, n)
		}
		if k.blockPC == 0 {
			t.Errorf("spawn site %#x: survivors have no blocking site", k.spawnPC)
		}
	}
	// The transient must have disappeared between the samples: exactly one
	// entry fewer, and its site present in sample 1 but not in sample 2.
	gone := 0
	for k := range first.groups {
		if _, ok := second.groups[k]; !ok {
			gone++
		}
	}
	if gone != 1 {
		t.Errorf("want exactly one spawn site freed on exit, got %d", gone)
	}
}
