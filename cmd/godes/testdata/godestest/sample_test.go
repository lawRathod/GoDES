// Package sample is an ordinary Go module that uses GoDES as a test library.
// cmd/godes copies this file into a temporary module and runs `godes test`
// against it, so the test exercises exactly what a user writes.
package sample

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/lawRathod/GoDES"
)

// TestTwoNodeTCP runs a server and a client on two simulated nodes. Assertions
// inside a node use w.T(): the t the test function closes over is the parent,
// and marking it would not fail this seed's subtest.
func TestTwoNodeTCP(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
		address := make(chan string, 1)
		w.Node("server", godes.NodeOptions{Hostname: "server"}, func() {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				w.T().Errorf("listen: %v", err)
				return
			}
			defer ln.Close()
			address <- ln.Addr().String()
			conn, err := ln.Accept()
			if err != nil {
				w.T().Errorf("accept: %v", err)
				return
			}
			defer conn.Close()
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil || line != "ping\n" {
				w.T().Errorf("server read %q, %v", line, err)
				return
			}
			if _, err := fmt.Fprintln(conn, "pong"); err != nil {
				w.T().Errorf("server write: %v", err)
				return
			}
			// The client closes when it has read the reply; only then does the
			// server close, so the reply cannot be cut off by its own close.
			_, _ = io.Copy(io.Discard, conn)
		})
		w.Node("client", godes.NodeOptions{Hostname: "client"}, func() {
			conn, err := net.Dial("tcp", <-address)
			if err != nil {
				w.T().Errorf("dial: %v", err)
				return
			}
			defer conn.Close()
			if _, err := fmt.Fprintln(conn, "ping"); err != nil {
				w.T().Errorf("client write: %v", err)
				return
			}
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil || line != "pong\n" {
				w.T().Errorf("client read %q, %v", line, err)
			}
		})
	})
}

// TestMountCrashRestart writes a file to a node's simulated disk, syncs it (and
// its directory entry), cuts the node's power, restarts it and reads the file
// back. It exercises World.Mount, World.Crash and World.Restart.
func TestMountCrashRestart(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}}, func(w *godes.World) {
		w.Node("disk", godes.NodeOptions{}, func() {
			root, err := w.Mount("disk")
			if err != nil {
				w.T().Errorf("mount: %v", err)
				return
			}
			// The root and the executable are the same names in every process, and statfs on the
			// mount is the simulated disk, not the host's.
			if root != "/tmp/godes-disk-disk" {
				w.T().Errorf("mount root = %q, want /tmp/godes-disk-disk", root)
			}
			if os.Args[0] != "/usr/local/bin/godes" {
				w.T().Errorf("os.Args[0] = %q, want /usr/local/bin/godes", os.Args[0])
			}
			var fs syscall.Statfs_t
			if err := syscall.Statfs(root, &fs); err != nil || fs.Type != 0xef53 {
				w.T().Errorf("statfs(%s) = type %#x, %v; want ext4 (0xef53)", root, fs.Type, err)
			}
			path := filepath.Join(root, "data")
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				w.T().Errorf("open: %v", err)
				return
			}
			if _, err := f.WriteString("durable"); err != nil {
				w.T().Errorf("write: %v", err)
				return
			}
			if err := f.Sync(); err != nil {
				w.T().Errorf("sync: %v", err)
				return
			}
			if err := f.Close(); err != nil {
				w.T().Errorf("close: %v", err)
				return
			}
			// A new file's name is durable only after its directory syncs.
			dir, err := os.Open(root)
			if err != nil {
				w.T().Errorf("open dir: %v", err)
				return
			}
			if err := dir.Sync(); err != nil {
				w.T().Errorf("sync dir: %v", err)
			}
			dir.Close()

			if err := w.Crash("disk", nil); err != nil {
				w.T().Errorf("crash: %v", err)
				return
			}
			if err := w.Restart("disk"); err != nil {
				w.T().Errorf("restart: %v", err)
				return
			}
			got, err := os.ReadFile(path)
			if err != nil {
				w.T().Errorf("read after restart: %v", err)
				return
			}
			if string(got) != "durable" {
				w.T().Errorf("after restart read %q, want %q", got, "durable")
			}
		})
	})
}

// TestPlantedFailure fails on seed 2 only. cmd/godes uses it to prove that the
// rerun command a failing seed prints reproduces both the failure and the
// trace hash.
func TestPlantedFailure(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1, 2}}, func(w *godes.World) {
		if w.Seed() == 2 {
			w.T().Errorf("planted failure for seed 2")
		}
	})
}

// TestPlantedRunFailure fails before its checks run: the node panics, World.Node
// records the failure, and the runner's Drive returns it. The row is a
// run-failed row, not a test-assertion abort, and its inputs are what make it
// replayable even though no check ever ran.
func TestPlantedRunFailure(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}}, func(w *godes.World) {
		w.Node("fails", godes.NodeOptions{}, func() {
			panic("planted node panic before the checks")
		})
	})
}

// TestLongTraceDivergence pads the schedule trace past the runtime's 262,144
// event prefix, then optionally adds one goroutine. The extra spawn is the
// first divergence between a record and a rerun that carries
// GODES_SAMPLE_EXTRA_GOROUTINE; replay must name its index, kind, goroutine and
// site even though the event is past the prefix, because the runtime keeps a
// rolling tail of the trace.
func TestLongTraceDivergence(t *testing.T) {
	pad := 0
	if v := godes.Getenv("GODES_SAMPLE_TRACE_PAD"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			t.Fatalf("GODES_SAMPLE_TRACE_PAD=%q: want a non-negative integer", v)
		}
		pad = n
	}
	extra := godes.Getenv("GODES_SAMPLE_EXTRA_GOROUTINE") != ""
	godes.Run(t, godes.Options{
		Seeds: []int64{1},
		Env:   []string{"GODES_SAMPLE_TRACE_PAD", "GODES_SAMPLE_EXTRA_GOROUTINE"},
	}, func(w *godes.World) {
		w.Node("perturbed", godes.NodeOptions{}, func() {
			for i := 0; i < pad; i++ {
				done := make(chan struct{})
				go func() { close(done) }()
				<-done
			}
			done := make(chan struct{})
			go func() { close(done) }()
			<-done
			if extra {
				extraDone := make(chan struct{})
				go func() { close(extraDone) }()
				<-extraDone
			}
			w.T().Errorf("planted failure for the long-trace divergence check")
		})
	})
}

// TestPerturbedGoroutine fails in both modes, so the record and its rerun have
// the same fingerprint and differ only in the trace. The knob is read through
// godes.Getenv and declared in Options.Env, so the runner records its value and
// a replay that omits it is refused rather than measuring a different world.
func TestPerturbedGoroutine(t *testing.T) {
	extraGoroutine := godes.Getenv("GODES_SAMPLE_EXTRA_GOROUTINE") != ""
	godes.Run(t, godes.Options{
		Seeds: []int64{1},
		Env:   []string{"GODES_SAMPLE_EXTRA_GOROUTINE"},
	}, func(w *godes.World) {
		w.Node("perturbed", godes.NodeOptions{}, func() {
			done := make(chan struct{})
			go func() { close(done) }()
			<-done
			if extraGoroutine {
				extra := make(chan struct{})
				go func() { close(extra) }()
				<-extra
			}
			w.T().Errorf("planted failure for the divergence check")
		})
	})
}

// TestDstfaultUnarmed is a no-fault cell for the tag-set contract. The same
// body must trace identically when built with dstseam and with
// dstseam,dstfault.
func TestDstfaultUnarmed(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}}, func(w *godes.World) {
		w.Node("tag", godes.NodeOptions{}, func() {
			done := make(chan struct{})
			go func() { close(done) }()
			<-done
		})
	})
}

// TestDstfaultControl is the failing control for the contract: one extra
// goroutine must move the trace, so an equality check that ignores a real
// scheduling change cannot pass.
func TestDstfaultControl(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}}, func(w *godes.World) {
		w.Node("tag", godes.NodeOptions{}, func() {
			done := make(chan struct{})
			go func() { close(done) }()
			<-done
			extra := make(chan struct{})
			go func() { close(extra) }()
			<-extra
		})
	})
}
