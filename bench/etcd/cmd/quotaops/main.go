package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

type result struct {
	Rev          int64  `json:"rev"`
	DBSizeBefore int64  `json:"dbsize_before"`
	InUse        int64  `json:"in_use"`
	CompactMs    int64  `json:"compact_ms"`
	DefragMs     int64  `json:"defrag_ms"`
	DBSizeAfter  int64  `json:"dbsize_after"`
	DisarmMs     int64  `json:"disarm_ms"`
	AlarmsBefore string `json:"alarms_before"`
	Err          string `json:"err,omitempty"`
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

func main() {
	endpoints := flag.String("endpoints", "http://127.0.0.1:2379", "etcd client endpoint (one member)")
	timeout := flag.Duration("timeout", 10*time.Minute, "per-RPC timeout")
	flag.Parse()

	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{*endpoints}, DialTimeout: 10 * time.Second})
	if err != nil {
		fmt.Fprintln(os.Stderr, "client:", err)
		os.Exit(1)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	r := result{}
	if st, err := cli.Status(ctx, *endpoints); err != nil {
		r.Err = "status: " + err.Error()
		emit(r)
	} else {
		r.Rev = st.Header.Revision
		r.DBSizeBefore = st.DbSize
		r.InUse = st.DbSizeInUse
	}
	if al, err := cli.AlarmList(ctx); err == nil {
		r.AlarmsBefore = fmt.Sprint(len(al.Alarms), " alarm(s)")
	} else {
		r.AlarmsBefore = "unreadable"
	}

	t := time.Now()
	if _, err := cli.Compact(ctx, r.Rev); err != nil {
		r.Err += " compact: " + err.Error()
	}
	r.CompactMs = ms(time.Since(t))

	t = time.Now()
	if _, err := cli.Defragment(ctx, *endpoints); err != nil {
		r.Err += " defrag: " + err.Error()
	}
	r.DefragMs = ms(time.Since(t))

	if st, err := cli.Status(ctx, *endpoints); err == nil {
		r.DBSizeAfter = st.DbSize
	}

	t = time.Now()
	if _, err := cli.AlarmDisarm(ctx, &clientv3.AlarmMember{}); err != nil {
		r.Err += " disarm: " + err.Error()
	}
	r.DisarmMs = ms(time.Since(t))

	emit(r)
}

func emit(r result) {
	b, _ := json.Marshal(r)
	fmt.Println(string(b))
}
