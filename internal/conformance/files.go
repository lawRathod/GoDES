package conformance

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func writeFile(env Env, name, data string) string {
	path := filepath.Join(env.Dir(), name)
	_ = os.WriteFile(path, []byte(data), 0o644)
	return path
}

var fileCreateAndRead = Case{
	Name: "files/create-and-read",
	Run: func(env Env) []string {
		path := writeFile(env, "hello.txt", "hello")
		data, readErr := os.ReadFile(path)
		st, statErr := os.Stat(path)
		facts := []string{
			Fact("data", string(data)),
			Fact("read-error", Kind(readErr)),
			Fact("stat-error", Kind(statErr)),
		}
		if statErr == nil {
			facts = append(facts, Fact("size", st.Size()))
		}
		return facts
	},
	Want: []string{"data=hello", "read-error=nil", "stat-error=nil", "size=5"},
}

var fileRenameOverExisting = Case{
	Name: "files/rename-over-existing",
	Run: func(env Env) []string {
		old := writeFile(env, "old.txt", "old")
		dst := writeFile(env, "dst.txt", "new")
		renameErr := os.Rename(old, dst)
		data, readErr := os.ReadFile(dst)
		_, statErr := os.Stat(old)
		return []string{
			Fact("rename", Kind(renameErr)),
			Fact("data", string(data)),
			Fact("read-error", Kind(readErr)),
			Fact("old-stat", Kind(statErr)),
		}
	},
	Want: []string{"rename=nil", "data=old", "read-error=nil", "old-stat=fs.ErrNotExist"},
}

var fileTruncate = Case{
	Name: "files/truncate-grow-and-shrink",
	Run: func(env Env) []string {
		path := writeFile(env, "truncate.txt", "abcdef")
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return []string{Fact("open", Kind(err))}
		}
		defer closeLater(f)
		shrinkErr := f.Truncate(3)
		shrunk, shrunkErr := os.ReadFile(path)
		growErr := f.Truncate(6)
		grown, grownErr := os.ReadFile(path)
		st, statErr := os.Stat(path)
		facts := []string{
			Fact("shrink", Kind(shrinkErr)),
			Fact("shrunk", hex.EncodeToString(shrunk)),
			Fact("shrunk-read", Kind(shrunkErr)),
			Fact("grow", Kind(growErr)),
			Fact("grown", hex.EncodeToString(grown)),
			Fact("grown-read", Kind(grownErr)),
			Fact("stat", Kind(statErr)),
		}
		if statErr == nil {
			facts = append(facts, Fact("size", st.Size()))
		}
		return facts
	},
	Want: []string{
		"shrink=nil", "shrunk=616263", "shrunk-read=nil",
		"grow=nil", "grown=616263000000", "grown-read=nil",
		"stat=nil", "size=6",
	},
}

var fileStatSizeAndMtimeOrder = Case{
	Name: "files/stat-size-and-mtime-order",
	Run: func(env Env) []string {
		a := writeFile(env, "a.txt", "a")
		time.Sleep(30 * time.Millisecond)
		b := writeFile(env, "b.txt", "bb")
		sa, errA := os.Stat(a)
		sb, errB := os.Stat(b)
		facts := []string{
			Fact("stat-a", Kind(errA)),
			Fact("stat-b", Kind(errB)),
		}
		if errA == nil && errB == nil {
			facts = append(facts,
				Fact("size-a", sa.Size()),
				Fact("size-b", sb.Size()),
				Fact("ordered", sb.ModTime().After(sa.ModTime())),
			)
		}
		return facts
	},
	Want: []string{"stat-a=nil", "stat-b=nil", "size-a=1", "size-b=2", "ordered=true"},
}

var fileChtimes = Case{
	Name: "files/chtimes",
	Run: func(env Env) []string {
		path := writeFile(env, "times.txt", "x")
		fixed := time.Unix(1577934245, 0).UTC()
		ctimeErr := os.Chtimes(path, fixed, fixed)
		st, statErr := os.Stat(path)
		facts := []string{
			Fact("chtimes", Kind(ctimeErr)),
			Fact("stat", Kind(statErr)),
		}
		if statErr == nil {
			facts = append(facts, Fact("mtime", st.ModTime().Unix()))
		}
		return facts
	},
	Want: []string{"chtimes=nil", "stat=nil", "mtime=1577934245"},
}

var fileFsyncUnderFault = Case{
	Name: "files/fsync-under-fault",
	Node: "fs-fault",
	Run: func(env Env) []string {
		path := filepath.Join(env.Dir(), "sync.txt")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return []string{Fact("open", Kind(err))}
		}
		defer closeLater(f)
		_, writeErr := f.Write([]byte("data"))
		syncErr := f.Sync()
		return []string{Fact("write", Kind(writeErr)), Fact("sync", Kind(syncErr))}
	},
	HostWant:   []string{"write=nil", "sync=nil"},
	SimWant:    []string{"write=nil", "sync=EIO"},
	Difference: "the host cannot inject EIO portably; the simulation reports a declared vfs.disk fail on fsync as EIO",
}

var fileFsyncSucceeds = Case{
	Name: "files/fsync-succeeds",
	Run: func(env Env) []string {
		path := filepath.Join(env.Dir(), "sync-ok.txt")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return []string{Fact("open", Kind(err))}
		}
		defer closeLater(f)
		_, writeErr := f.Write([]byte("data"))
		syncErr := f.Sync()
		return []string{Fact("write", Kind(writeErr)), Fact("sync", Kind(syncErr))}
	},
	Want: []string{"write=nil", "sync=nil"},
}

var fileDirectoryListing = Case{
	Name: "files/directory-listing",
	Run: func(env Env) []string {
		dir := env.Dir()
		mkdirErr := os.Mkdir(filepath.Join(dir, "sub"), 0o755)
		writeFile(env, "b.txt", "b")
		writeFile(env, "a.txt", "a")
		_ = os.WriteFile(filepath.Join(dir, "sub", "c.txt"), []byte("c"), 0o644)
		entries, err := os.ReadDir(dir)
		names := make([]string, 0, len(entries))
		subIsDir := false
		for _, e := range entries {
			names = append(names, e.Name())
			if e.Name() == "sub" {
				subIsDir = e.IsDir()
			}
		}
		return []string{
			Fact("mkdir", Kind(mkdirErr)),
			Fact("readdir", Kind(err)),
			Fact("names", strings.Join(names, ",")),
			Fact("sub-is-dir", subIsDir),
		}
	},
	Want: []string{"mkdir=nil", "readdir=nil", "names=a.txt,b.txt,sub", "sub-is-dir=true"},
}

var fileRemoveOpen = Case{
	Name: "files/remove-open-file",
	Run: func(env Env) []string {
		path := writeFile(env, "open.txt", "keep")
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return []string{Fact("open", Kind(err))}
		}
		defer closeLater(f)
		removeErr := os.Remove(path)
		_, statErr := os.Stat(path)
		buf := make([]byte, 4)
		n, readErr := f.Read(buf)
		written, writeErr := f.Write([]byte("!"))
		st, fstatErr := f.Stat()
		facts := []string{
			Fact("remove", Kind(removeErr)),
			Fact("stat-after-remove", Kind(statErr)),
			Fact("read", string(buf[:n])),
			Fact("read-error", Kind(readErr)),
			Fact("write", written),
			Fact("write-error", Kind(writeErr)),
			Fact("fstat", Kind(fstatErr)),
		}
		if fstatErr == nil {
			facts = append(facts, Fact("size", st.Size()))
		}
		return facts
	},
	Want: []string{
		"remove=nil", "stat-after-remove=fs.ErrNotExist",
		"read=keep", "read-error=nil",
		"write=1", "write-error=nil", "fstat=nil", "size=5",
	},
}

var fileOExcl = Case{
	Name: "files/o-excl",
	Run: func(env Env) []string {
		existing := writeFile(env, "existing.txt", "x")
		f, err := os.OpenFile(existing, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if f != nil {
			_ = f.Close()
		}
		fresh := filepath.Join(env.Dir(), "fresh.txt")
		nf, nerr := os.OpenFile(fresh, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if nf != nil {
			_ = nf.Close()
		}
		return []string{
			Fact("existing", Kind(err)),
			Fact("fresh", Kind(nerr)),
		}
	},
	Want: []string{"existing=fs.ErrExist", "fresh=nil"},
}

var fileOAppend = Case{
	Name: "files/o-append",
	Run: func(env Env) []string {
		path := filepath.Join(env.Dir(), "append.txt")
		first, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			return []string{Fact("open-first", Kind(err))}
		}
		defer closeLater(first)
		_, err1 := first.Write([]byte("one"))
		second, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return []string{Fact("open-second", Kind(err))}
		}
		defer closeLater(second)
		_, err2 := second.Write([]byte("two"))
		_, err3 := first.Write([]byte("three"))
		_ = first.Close()
		_ = second.Close()
		data, readErr := os.ReadFile(path)
		return []string{
			Fact("write-1", Kind(err1)),
			Fact("open-second", "nil"),
			Fact("write-2", Kind(err2)),
			Fact("write-3", Kind(err3)),
			Fact("read", string(data)),
			Fact("read-error", Kind(readErr)),
		}
	},
	Want: []string{"write-1=nil", "open-second=nil", "write-2=nil", "write-3=nil", "read=onetwothree", "read-error=nil"},
}

var procDiskstats = Case{
	Name: "proc/diskstats",
	Run: func(env Env) []string {
		_, readErr := os.ReadFile("/proc/diskstats")
		st, statErr := os.Stat("/proc/diskstats")
		facts := []string{
			Fact("read-error", Kind(readErr)),
			Fact("stat-error", Kind(statErr)),
		}
		if statErr == nil {
			facts = append(facts, Fact("regular", st.Mode().IsRegular()))
		}
		return facts
	},
	Want: []string{"read-error=nil", "stat-error=nil", "regular=true"},
}
