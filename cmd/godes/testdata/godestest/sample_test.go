// Package sample is an ordinary Go module that uses GoDES as a test library.
// cmd/godes copies this file into a temporary module and runs `godes test`
// against it, so the test exercises exactly what a user writes.
package sample

import (
	"bufio"
	"fmt"
	"io"
	"net"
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
