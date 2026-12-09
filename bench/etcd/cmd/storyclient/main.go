package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

func main() {
	var (
		endpoints  = flag.String("endpoints", "http://127.0.0.1:2379", "etcd client endpoint")
		keys       = flag.Int("keys", 9600, "size of the fixed key set")
		valueBytes = flag.Int("value", 4096, "value bytes per write")
		rate       = flag.Float64("rate", 40, "arrival rate, writes/s (the burst is added on top)")
		horizon    = flag.Duration("horizon", 32*time.Minute, "run length")
		burstAt    = flag.Duration("burst-at", 30*time.Second, "when the burst starts (0 disables)")
		burstW     = flag.Int("burst-writes", 3000, "extra writes in the burst")
		burstWin   = flag.Duration("burst-window", 30*time.Second, "the burst is spread over this window")
		workers    = flag.Int("workers", 64, "concurrent writers")
		retry      = flag.Duration("retry", 250*time.Millisecond, "fixed retry interval for a refused write")
		fill       = flag.Bool("fill", false, "write the live set once and exit (no load phase)")
		queueCap   = flag.Int("queue-cap", 0, "client queue bound in writes; 0 = unbounded. Above it the arrival is shed")
		out        = flag.String("out", "", "CSV output path")
		label      = flag.String("label", "", "label written into the CSV comment line")
	)
	flag.Parse()

	cli, err := clientv3.New(clientv3.Config{Endpoints: strings.Split(*endpoints, ","), DialTimeout: 10 * time.Second,
		AutoSyncInterval: 0, RejectOldCluster: false})
	if err != nil {
		fmt.Fprintln(os.Stderr, "client:", err)
		os.Exit(1)
	}
	defer cli.Close()
	ctx := context.Background()
	// Status takes ONE endpoint; the comma list is for the client's load balancing.
	statusEndpoint := strings.Split(*endpoints, ",")[0]
	val := make([]byte, *valueBytes)
	for i := range val {
		val[i] = byte('a' + i%26)
	}
	key := func(i int) string { return fmt.Sprintf("registry/status/%06d", i) }

	if *fill {
		start := time.Now()
		var wg sync.WaitGroup
		sem := make(chan struct{}, *workers)
		for i := 0; i < *keys; i++ {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int) {
				defer wg.Done()
				defer func() { <-sem }()
				if _, err := cli.Put(ctx, key(i), string(val)); err != nil {
					fmt.Fprintf(os.Stderr, "fill %d: %v\n", i, err)
				}
			}(i)
		}
		wg.Wait()
		st, _ := cli.Status(ctx, statusEndpoint)
		fmt.Printf("FILL keys=%d value=%d wall=%.1fs dbSize=%d inUse=%d rev=%d\n",
			*keys, *valueBytes, time.Since(start).Seconds(), st.DbSize, st.DbSizeInUse, st.Header.Revision)
		return
	}

	type jobT struct{ i int }
	// The queue is the client's own buffer: unbounded in this arm, so it is sized far above what a run can hold.
	queue := make(chan jobT, 8_000_000)

	var accepted, refused, errored, inflight, queuePeak, dropped int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				atomic.AddInt64(&inflight, 1)
				for {
					_, err := cli.Put(ctx, key(j.i), string(val))
					if err == nil {
						atomic.AddInt64(&accepted, 1)
						break
					}
					if strings.Contains(err.Error(), "database space exceeded") {
						atomic.AddInt64(&refused, 1) // NOSPACE: the quota gate
					} else {
						atomic.AddInt64(&errored, 1) // Unavailable / timeout: the member was busy, not refusing
					}
					select {
					case <-stop:
						atomic.AddInt64(&inflight, -1)
						return
					case <-time.After(*retry):
					}
				}
				atomic.AddInt64(&inflight, -1)
			}
		}()
	}

	start := time.Now()
	// Arrival generator: one job every 1/rate, plus the burst spread over its window.
	go func() {
		period := time.Duration(float64(time.Second) / *rate)
		t := time.NewTicker(period)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if *queueCap > 0 && len(queue) >= *queueCap {
					atomic.AddInt64(&dropped, 1) // bounded arm: the queue is full, the arrival is shed
					continue
				}
				select {
				case queue <- jobT{i: int(time.Since(start).Nanoseconds() / 1000 % int64(*keys))}:
				default:
					// the 8M buffer is the far end of "unbounded": no run here fills it
				}
			}
		}
	}()
	if *burstW > 0 {
		go func() {
			at := *burstAt
			select {
			case <-stop:
				return
			case <-time.After(at):
			}
			gap := *burstWin / time.Duration(*burstW)
			for i := 0; i < *burstW; i++ {
				if *queueCap > 0 && len(queue) >= *queueCap {
					atomic.AddInt64(&dropped, 1)
					continue
				}
				select {
				case <-stop:
					return
				case queue <- jobT{i: (i * 7) % *keys}:
				default:
				}
				if gap > 0 {
					time.Sleep(gap)
				}
			}
		}()
	}

	var rows [][]string
	sampler := time.NewTicker(time.Second)
	defer sampler.Stop()
	nextMark := time.Second
	burstFrom, burstTo := *burstAt, *burstAt+*burstWin
	for {
		select {
		case <-sampler.C:
			el := time.Since(start).Round(time.Second)
			st, err := cli.Status(ctx, statusEndpoint)
			var db, inUse int64
			if err == nil {
				db, inUse = st.DbSize, st.DbSizeInUse
			}
			al, aerr := cli.AlarmList(ctx)
			nAl := 0
			if aerr == nil {
				nAl = len(al.Alarms)
			}
			q := int64(len(queue))
			if q > atomic.LoadInt64(&queuePeak) {
				atomic.StoreInt64(&queuePeak, q)
			}
			inB := 0
			if el >= burstFrom && el < burstTo {
				inB = 1
			}
			rows = append(rows, []string{
				strconv.Itoa(int(el.Seconds())), strconv.FormatInt(db, 10), strconv.FormatInt(inUse, 10),
				strconv.Itoa(nAl), strconv.FormatInt(atomic.LoadInt64(&accepted), 10),
				strconv.FormatInt(atomic.LoadInt64(&refused), 10), strconv.FormatInt(q, 10),
				strconv.FormatInt(atomic.LoadInt64(&inflight), 10), strconv.Itoa(inB),
				strconv.FormatInt(atomic.LoadInt64(&dropped), 10),
				strconv.FormatInt(atomic.LoadInt64(&errored), 10),
			})
			nextMark += time.Second
			if time.Since(start) >= *horizon {
				goto done
			}
		case <-time.After(time.Until(start.Add(*horizon))):
			goto done
		}
	}
done:
	close(stop)
	time.Sleep(*retry + 50*time.Millisecond)
	close(queue)
	wg.Wait()

	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "csv:", err)
			os.Exit(1)
		}
		fmt.Fprintf(f, "# label=%s keys=%d value=%d rate=%v burst=%d@%s/%s retry=%s workers=%d horizon=%s start=%s\n",
			*label, *keys, *valueBytes, *rate, *burstW, *burstAt, *burstWin, *retry, *workers, *horizon,
			start.UTC().Format(time.RFC3339))
		w := csv.NewWriter(f)
		w.Write([]string{"t_s", "db_size", "in_use", "alarm", "accepted", "refused", "queue", "inflight", "burst", "dropped", "errored"})
		w.WriteAll(rows)
		w.Flush()
		f.Close()
	}
	fmt.Printf("DONE accepted=%d nospace=%d errored=%d dropped=%d peak_queue=%d wall=%.0fs\n",
		atomic.LoadInt64(&accepted), atomic.LoadInt64(&refused), atomic.LoadInt64(&errored),
		atomic.LoadInt64(&dropped), atomic.LoadInt64(&queuePeak), time.Since(start).Seconds())
}
