package vfs

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// scenarioDigest runs a fixed sequence over two nodes (creates, journaled and raw writes, a
// rename, an unlink, a crash) and returns the digest. Each call gets fresh scratch directories,
// kernel objects and descriptors, so none of those may reach the digest.
func scenarioDigest(t *testing.T) string {
	t.Helper()
	d := New()
	defer d.Close()
	for _, node := range []string{"n2", "n1"} {
		m, err := d.Mount(node)
		must(t, err)
		f, err := m.Open("wal/0001", os.O_RDWR|os.O_CREATE)
		must(t, err)
		writeAt(t, f, "record:"+node, 0)
		must(t, f.Sync())
		must(t, m.SyncDir("wal"))
		writeAt(t, f, "unsynced", 3)
		_ = f.Close()
		raw, err := m.OpenFile("db", os.O_RDWR|os.O_CREATE, 0o600)
		must(t, err)
		_, err = raw.WriteAt([]byte("pages-"+node), 4096)
		must(t, err)
		must(t, m.Sync("db"))
		_ = raw.Close()
		must(t, m.SyncDir("."))
		must(t, m.Rename("db", "db.old"))
		tmp, err := m.Open("tmp", os.O_RDWR|os.O_CREATE)
		must(t, err)
		writeAt(t, tmp, "x", 0)
		_ = tmp.Close()
		must(t, m.Remove("tmp"))
	}
	must(t, d.Crash("n2"))
	must(t, d.Restart("n2"))
	dg, err := d.Digest()
	must(t, err)
	return dg
}

const digestChildEnv = "GODES_VFS_DIGEST_CHILD"

// TestDigestAcrossProcesses re-executes the test binary three times; each child runs the same
// scenario in its own process (other scratch paths, descriptors, inode numbers and addresses)
// and every digest must equal the parent's.
func TestDigestAcrossProcesses(t *testing.T) {
	if os.Getenv(digestChildEnv) == "1" {
		os.Stdout.WriteString("VFSDIGEST=" + scenarioDigest(t) + "\n")
		return
	}
	want := scenarioDigest(t)
	exe, err := os.Executable()
	must(t, err)
	for i := 0; i < 3; i++ {
		cmd := exec.Command(exe, "-test.run=^TestDigestAcrossProcesses$", "-test.count=1")
		cmd.Env = append(os.Environ(), digestChildEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child %d: %v\n%s", i, err, out)
		}
		got := ""
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			if s, ok := strings.CutPrefix(sc.Text(), "VFSDIGEST="); ok {
				got = s
			}
		}
		if got != want {
			t.Fatalf("child %d digest %q, parent %q\n%s", i, got, want, out)
		}
	}
}

// The digest separates states a weaker digest would merge: the same bytes under swapped nodes,
// and the same live bytes with a different durable image.
func TestDigestSeparatesStates(t *testing.T) {
	two := func(a, b string, syncB bool) string {
		d := New()
		defer d.Close()
		for node, s := range map[string]string{"n1": a, "n2": b} {
			m, err := d.Mount(node)
			must(t, err)
			f, err := m.Open("data", os.O_RDWR|os.O_CREATE)
			must(t, err)
			writeAt(t, f, s, 0)
			if node == "n1" || syncB {
				must(t, f.Sync())
			}
			must(t, m.SyncDir("."))
			_ = f.Close()
		}
		dg, err := d.Digest()
		must(t, err)
		return dg
	}
	base := two("one", "two", true)
	if base != two("one", "two", true) {
		t.Fatal("digest is not stable within a process")
	}
	if base == two("two", "one", true) {
		t.Fatal("swapping the two nodes' bytes left the digest unchanged")
	}
	if base == two("one", "two", false) {
		t.Fatal("an unsynced file has the same digest as a synced one")
	}

	// The same file on the other node, with both nodes mounted.
	onNode := func(node string) string {
		d := New()
		defer d.Close()
		for _, n := range []string{"n1", "n2"} {
			m, err := d.Mount(n)
			must(t, err)
			if n == node {
				durableFile(t, m, "data", "x")
			}
		}
		dg, err := d.Digest()
		must(t, err)
		return dg
	}
	if onNode("n1") == onNode("n2") {
		t.Fatal("moving a file to the other node left the digest unchanged")
	}
}
