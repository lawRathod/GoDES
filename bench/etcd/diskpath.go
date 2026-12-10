package etcd

import (
	"github.com/lawRathod/GoDES/runner"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/net/seam"
)

// pathCost is a disk model that KEYS ON THE FILE.
type pathCost struct {
	// Flat costs, applied to every file, when no per-class pin was declared.
	Read, Write, Fsync time.Duration
	// Per-class fsync costs, used when PerClass is set.
	WALFsync, DbFsync time.Duration
	PerClass          bool
}

var _ seam.FileCost = pathCost{}

// diskClass names the file a call touched, from the path the seam resolved. Anything the two classes do
// not claim is "other": the model charges it only through the flat costs.
func diskClass(path string) string {
	// etcd's names, as the store actually creates them: the WAL directory is `wal` (and `wal.tmp` while
	// it is being built), and the bbolt file is `snap/db` (and `snap/db.tmp.NNNN` on creation).
	switch {
	case strings.Contains(path, "/wal"), strings.Contains(path, "/wal.tmp"):
		return "wal"
	case strings.Contains(path, "/snap/db"):
		return "db"
	}
	return "other"
}

// Cost implements seam.FileCost. Pure in its arguments and draw (this model ignores draw: it charges a
// fixed cost per kind, and its purpose is attribution, not variance).
func (p pathCost) Cost(c seam.FileCall, _ float64) time.Duration {
	if c.Kind != seam.FileFsync {
		switch c.Kind {
		case seam.FileRead:
			diskAdd(c.Path, 0)
			return p.Read
		case seam.FileWrite:
			diskAdd(c.Path, 0)
			return p.Write
		}
		return 0
	}
	ms := p.Fsync
	if p.PerClass {
		switch diskClass(c.Path) {
		case "wal":
			ms = p.WALFsync
		case "db":
			ms = p.DbFsync
		default:
			ms = 0
		}
	}
	diskAdd(c.Path, ms.Milliseconds())
	return ms
}

// ResetFileCost clears the per-arm attribution. The runner calls ResetFileIO at the start of every
// arm, so a second arm's disk_by_file cannot inherit the first one's files.
func (pathCost) ResetFileCost() { ResetDiskByFile() }

// Name is what the record says the model was.
func (p pathCost) Name() string {
	if p.PerClass {
		return "by-path(wal=" + itoa64(p.WALFsync.Milliseconds()) + "ms,db=" + itoa64(p.DbFsync.Milliseconds()) + "ms)"
	}
	return "by-path(all=" + itoa64(p.Fsync.Milliseconds()) + "ms)"
}

// diskPinsSet reports whether this run declared ANY disk knob, including one pinned to zero.
func diskPinsSet() bool {
	ps, err := runner.Pins()
	if err != nil {
		return false
	}
	for _, p := range ps {
		if strings.HasPrefix(p.Name, "disk_") {
			return true
		}
	}
	return false
}

// diskByFile is the handler's own account of what it charged, by file: the attribution the seam cannot
// give (the seam records by KIND, not by path). Process-global because one process runs one cell.
var diskByFile = struct {
	mu    sync.Mutex
	ms    map[string]int64
	calls map[string]uint64
}{}

func diskAdd(path string, ms int64) {
	diskByFile.mu.Lock()
	if diskByFile.ms == nil {
		diskByFile.ms, diskByFile.calls = map[string]int64{}, map[string]uint64{}
	}
	diskByFile.ms[path] += ms
	diskByFile.calls[path]++
	diskByFile.mu.Unlock()
}

// ResetDiskByFile zeroes the attribution, so a second arm cannot inherit the first one's charge.
func ResetDiskByFile() {
	diskByFile.mu.Lock()
	diskByFile.ms, diskByFile.calls = map[string]int64{}, map[string]uint64{}
	diskByFile.mu.Unlock()
}

// DiskByFileReport is the attribution, class by class and file by file, sorted so two rows diff cleanly.
func DiskByFileReport() any {
	diskByFile.mu.Lock()
	defer diskByFile.mu.Unlock()
	byClass := map[string]any{}
	perFile := map[string]any{}
	paths := make([]string, 0, len(diskByFile.calls))
	for p := range diskByFile.calls {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		perFile[p] = map[string]any{"calls": diskByFile.calls[p], "charged_ms": diskByFile.ms[p]}
		cl := diskClass(p)
		c, _ := byClass[cl].(map[string]any)
		if c == nil {
			c = map[string]any{"calls": uint64(0), "charged_ms": int64(0)}
			byClass[cl] = c
		}
		c["calls"] = c["calls"].(uint64) + diskByFile.calls[p]
		c["charged_ms"] = c["charged_ms"].(int64) + diskByFile.ms[p]
	}
	return map[string]any{"by_class": byClass, "by_file": perFile}
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
