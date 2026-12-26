package vfs

import (
	"bytes"
	"errors"
	"testing"
)

// A sink descriptor hands its writes to the callback with the caller's node and reports them
// written, answers sync and truncate itself, leaves stat to the kernel object, and is forgotten
// at close. The stock build cannot mark a descriptor, so the routing is driven through call.
func TestSinkRoutesWritesToCallback(t *testing.T) {
	ip := &Interposer{d: New(), nodeName: func(uint32) string { return "" }, fds: map[int]*hookFD{}, bypass: map[string]uint64{}, procDenied: map[string]uint64{}}

	if err := ip.Sink(1000, func(uint32, []byte) {}); !errors.Is(err, ErrNoSeam) {
		t.Fatalf("Sink in a stock build: %v, want ErrNoSeam", err)
	}
	if len(ip.fds) != 0 {
		t.Fatalf("Sink in a stock build recorded %d descriptors", len(ip.fds))
	}

	var nodes []uint32
	var got []byte
	ip.fds[1000] = &hookFD{sink: func(node uint32, p []byte) {
		nodes = append(nodes, node)
		got = append(got, p...)
	}}

	for _, op := range []uint32{opWrite, opPwrite} {
		p := []byte("a\n")
		r, _, _, _, _, handled, err := ip.call(op, 7, 1000, "", "", 0, 0, -1, p)
		if r != len(p) || !handled || err != nil {
			t.Fatalf("op %d: r=%d handled=%v err=%v, want %d true nil", op, r, handled, err, len(p))
		}
	}
	if len(nodes) != 2 || nodes[0] != 7 || nodes[1] != 7 {
		t.Fatalf("callback nodes %v, want [7 7]", nodes)
	}
	if !bytes.Equal(got, []byte("a\na\n")) {
		t.Fatalf("callback bytes %q, want %q", got, "a\na\n")
	}

	if _, _, _, _, _, handled, err := ip.call(opSync, 7, 1000, "", "", 0, 0, 0, nil); !handled || err != nil {
		t.Fatalf("sync: handled=%v err=%v, want true nil", handled, err)
	}
	if _, _, _, _, _, handled, _ := ip.call(opFstat, 7, 1000, "", "", 0, 0, 0, nil); handled {
		t.Fatal("fstat on a sink was handled, want the stock path")
	}
	if _, _, _, _, _, handled, _ := ip.call(opClose, 7, 1000, "", "", 0, 0, 0, nil); handled {
		t.Fatal("close on a sink was handled, want the stock path")
	}
	if _, ok := ip.fds[1000]; ok {
		t.Fatal("close left the sink descriptor tracked")
	}
}
