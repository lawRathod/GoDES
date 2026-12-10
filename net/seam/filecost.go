package seam

import (
	"sync"
	"time"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/vfs"
)

// FileOp is the kind of file call a cost is asked about. The seam models the three that carry
// storage cost; everything else a file does (open, close, truncate, mmap) is counted as bypassed.
type FileOp uint8

const (
	// FileRead is a read, pread or readv.
	FileRead FileOp = iota + 1
	// FileWrite is a write, pwrite or writev.
	FileWrite
	// FileFsync is fsync or fdatasync: the durability barrier.
	FileFsync
)

func (o FileOp) String() string {
	switch o {
	case FileRead:
		return "read"
	case FileWrite:
		return "write"
	case FileFsync:
		return "fsync"
	}
	return "unknown"
}

// FileCall is one file call, as much of it as the seam knows. It is what a bench's model is handed.
type FileCall struct {
	// Kind is the call being charged.
	Kind FileOp
	// Path is the file the fd belongs to, resolved once per fd from /proc/self/fd. Empty when it
	// could not be resolved (a closed fd, or a kernel without /proc), which a model must tolerate.
	Path string
	// Bytes is how many bytes this call moves. 0 for fsync.
	Bytes int
	// Unsynced is how many bytes written to THIS file have not been fsynced yet, as of this call --
	// the quantity that makes a barrier cost something. 0 for a read.
	Unsynced int
}

// FileCost is a bench's model of what a file call costs, on the run's clock.
type FileCost interface {
	Cost(c FileCall, draw float64) time.Duration
}

// FileCostReset is an optional interface for a model with per-run attribution. ResetFileIO calls
// it, so a second arm starts from an empty account rather than inheriting the first one's calls.
// A model whose state is a pure function of its arguments does not implement it.
type FileCostReset interface {
	ResetFileCost()
}

// FileIOStat is what one kind of call was charged, as the seam saw it: independent of the handler,
// so a model that silently declines to charge still shows up as calls with no time.
type FileIOStat struct {
	Calls     uint64 `json:"calls"`
	ChargedMs int64  `json:"charged_ms"`
}

// FileIO is the seam's own account of the charge, recorded beside the transport's.
type FileIO struct {
	Read      FileIOStat `json:"read"`
	Write     FileIOStat `json:"write"`
	Fsync     FileIOStat `json:"fsync"`
	Uncovered uint64     `json:"uncovered"`
	Bypassed  uint64     `json:"bypassed"`
	// Model names the handler that produced the charge (its Go type), so a record says WHICH model
	// ran even before the pins are read. Empty when no cost was declared.
	Model string `json:"model,omitempty"`
}

// Empty reports whether nothing at all was recorded, so a record can omit the section rather than
// carry a row of zeroes that reads like a measurement.
func (f FileIO) Empty() bool {
	return f.Read.Calls == 0 && f.Write.Calls == 0 && f.Fsync.Calls == 0 && f.Uncovered == 0 && f.Bypassed == 0
}

// fileIOState is the process-wide half of the charge: the runtime can hold one dispatch function, so
// one registry is active at a time (the same reason the net hooks are process-global).
var fileIO = struct {
	mu     sync.Mutex
	active *Registry
	// miss counts calls that arrived with no model installed: a probe for "the hook fired but there
	// was nothing to ask", which is otherwise indistinguishable from "the hook never fired".
	miss uint64
	// seen counts every call that reached the charge, charged or not.
	seen uint64
}{}

// FileCostProbe reports (seen, miss): calls that reached the charge, and calls that found no model.
func FileCostProbe() (uint64, uint64) {
	fileIO.mu.Lock()
	defer fileIO.mu.Unlock()
	return fileIO.seen, fileIO.miss
}

// SetFileCost installs the bench's model.
func (r *Registry) SetFileCost(c FileCost) bool {
	r.fio.cost = c
	if c == nil {
		r.fio.model = ""
	} else {
		r.fio.model = typeName(c)
	}
	fileIO.mu.Lock()
	fileIO.active = r
	fileIO.mu.Unlock()
	return rtseam.RegisterFileCharge(fileCharge)
}

// FileIOStats returns the charge's own account and clears nothing: a reader resets it at the start of
// a run the same way it resets the durability counter.
func (r *Registry) FileIOStats() FileIO {
	r.fio.mu.Lock()
	defer r.fio.mu.Unlock()
	return FileIO{
		Read:      r.fio.read,
		Write:     r.fio.write,
		Fsync:     r.fio.fsync,
		Uncovered: r.fio.uncovered,
		Bypassed:  r.fio.bypassed,
		Model:     r.fio.model,
	}
}

// ResetFileIO zeroes the account, so a second arm cannot inherit the first one's calls. A model
// with its own per-run attribution is asked to clear it here too: this is the per-arm reset point
// the runner already uses for the durability counter.
func (r *Registry) ResetFileIO() {
	r.fio.mu.Lock()
	r.fio.read, r.fio.write, r.fio.fsync = FileIOStat{}, FileIOStat{}, FileIOStat{}
	r.fio.uncovered, r.fio.bypassed = 0, 0
	r.fio.unsynced = map[int]int{}
	r.fio.paths = map[int]string{}
	cost := r.fio.cost
	r.fio.mu.Unlock()
	if c, ok := cost.(FileCostReset); ok {
		c.ResetFileCost()
	}
}

// fileCostState is one registry's model, its account and its per-fd bookkeeping.
type fileCostState struct {
	mu   sync.Mutex
	cost FileCost
	// model is the handler's type name, for the record.
	model              string
	read, write, fsync FileIOStat
	uncovered          uint64
	bypassed           uint64
	// unsynced is bytes written per fd since that fd last fsynced: the quantity a barrier pays for.
	unsynced map[int]int
	// paths caches fd -> path, resolved once per fd.
	paths map[int]string
}

// fileOpOf maps the runtime's op code onto the bench-visible kind. Pread/pwrite are reads and writes:
// a bench models the operation, not the variant of the syscall that carried it.
func fileOpOf(op uint32) (FileOp, bool) {
	switch op {
	case 1, 2: // dstIOOpRead, dstIOOpPread
		return FileRead, true
	case 3, 4: // dstIOOpWrite, dstIOOpPwrite
		return FileWrite, true
	case 5: // dstIOOpFsync
		return FileFsync, true
	}
	return 0, false
}

// fileCharge is the one function the runtime calls.
func fileCharge(op, fd, n uint32, draw uint64, raw bool) int64 {
	fileIO.mu.Lock()
	r := fileIO.active
	fileIO.mu.Unlock()
	if r == nil || r.fio.cost == nil {
		fileIO.miss++
		return 0
	}
	fileIO.mu.Lock()
	fileIO.seen++
	fileIO.mu.Unlock()
	if raw {
		if op == 5 { // fsync
			f := &r.fio
			f.mu.Lock()
			f.bypassed++
			f.mu.Unlock()
		}
		return 0
	}
	kind, known := fileOpOf(op)
	if !known {
		// op 0 is the seam's "no kind" marker (vectored/copy/truncate): counted, never priced.
		if op == 0 {
			ChargeUncovered()
		}
		return 0
	}
	f := &r.fio
	f.mu.Lock()
	if f.unsynced == nil {
		f.unsynced = map[int]int{}
		f.paths = map[int]string{}
	}
	path := resolvePath(int(fd))
	call := FileCall{Kind: kind, Path: path, Bytes: int(n), Unsynced: f.unsynced[int(fd)]}
	switch kind {
	case FileWrite:
		f.unsynced[int(fd)] += int(n)
	case FileFsync:
		// The barrier is what makes the unsynced bytes durable; the MODEL still sees how much was
		// pending, which is why the counter is cleared after the call is built and not before.
		f.unsynced[int(fd)] = 0
	}
	cost := f.cost
	f.mu.Unlock()

	// One draw per charged call, normalised to [0,1): the handler's only source of variation.
	d := float64(draw>>11) / float64(uint64(1)<<53)
	delay := cost.Cost(call, d)
	if delay < 0 {
		delay = 0 // a negative cost is a clock going backwards; refuse it rather than rewind
	}
	ms := delay.Milliseconds()

	f.mu.Lock()
	switch kind {
	case FileRead:
		f.read.Calls++
		f.read.ChargedMs += ms
	case FileWrite:
		f.write.Calls++
		f.write.ChargedMs += ms
	case FileFsync:
		f.fsync.Calls++
		f.fsync.ChargedMs += ms
	}
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	return ms
}

// ChargeUncovered records a file call the model has no kind for. The runtime calls it (op 0) from the
// trap funnel for the vectored/copy/truncate calls it sees; nothing is charged for them.
func ChargeUncovered() {
	fileIO.mu.Lock()
	r := fileIO.active
	fileIO.mu.Unlock()
	if r == nil || r.fio.cost == nil {
		return
	}
	r.fio.mu.Lock()
	r.fio.uncovered++
	r.fio.mu.Unlock()
}

func typeName(c FileCost) string {
	switch c := c.(type) {
	case interface{ Name() string }:
		return c.Name()
	}
	return "custom"
}

// resolvePath is the one place a path is learned.
func resolvePath(fd int) string {
	// A descriptor on the simulated disk is a memfd: /proc names the kernel object, the
	// interposer names the file.
	if p, ok := vfs.HookedPath(fd); ok {
		return p
	}
	return procPath(fd)
}
