package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/spotlight/etcd/storm"
)

func main() {
	var (
		endpoints = flag.String("endpoints", "http://127.0.0.1:2379", "etcd client endpoint (one member)")
		retry     = flag.String("retry", "sync", "retry discipline: sync | backoff | jitter")
		workers   = flag.Int("workers", 8, "concurrent writers (the application's concurrency limit)")
		queue     = flag.Int("queue", 400, "client-side queue capacity, i.e. how much work may accumulate")
		value     = flag.Int("value", 4096, "value bytes per write")
		fillCap   = flag.Int("fill-cap", 40000, "max fill attempts before giving up")
		stormFor  = flag.Duration("storm", 20*time.Second, "how long the storm phase runs")
		holdFor   = flag.Duration("hold", 0, "keep a LIVE workload arriving at the read-only member for this long before recovering")
		holdEvery = flag.Duration("hold-every", 20*time.Millisecond, "pace of one worker's attempt during the hold")
		seed      = flag.Int64("seed", 1, "jitter seed (reproducible arms)")
		loadOnly  = flag.Bool("load-only", false, "time a load against the DEPLOYMENT's own quota: no fill, no hold, no recovery. The first bucket with the alarm up is t_latch")
		duration  = flag.Duration("dial-timeout", 10*time.Second, "client dial timeout")
	)
	flag.Parse()

	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{*endpoints}, DialTimeout: *duration})
	if err != nil {
		fmt.Fprintf(os.Stderr, "client: %v\n", err)
		os.Exit(1)
	}
	defer cli.Close()

	cfg := storm.Config{
		Policy:     storm.Policy(*retry),
		Workers:    *workers,
		Queue:      *queue,
		ValueBytes: *value,
		FillCap:    *fillCap,
		StormFor:   *stormFor,
		HoldFor:    *holdFor,
		HoldEvery:  *holdEvery,
		Bucket:     250 * time.Millisecond,
		Seed:       *seed,
		LoadOnly:   *loadOnly,
	}
	rep := storm.Run(context.Background(), cli, *endpoints, cfg)
	for _, line := range rep.Lines() {
		fmt.Println(line)
	}
	for _, b := range rep.Buckets {
		fmt.Printf("BUCKET at_ms=%d attempts=%d ok=%d failed=%d queue=%d alarm=%v\n",
			b.AtMs, b.Attempts, b.OK, b.Failed, b.QueueLen, b.AlarmUp)
	}
	if rep.AlarmReRaised {
		os.Exit(3) // a distinguishable code for "the recovery reversed itself"
	}
}
