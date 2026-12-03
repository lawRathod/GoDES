package tasqueue

import (
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	tasq "github.com/kalbhor/tasqueue/v2"
)

// JobCtx and Handler name the real Tasqueue types this bench hands around, so the rest of the package never imports the submodule for them.
type (
	JobCtx  = tasq.JobCtx
	Handler = func([]byte, JobCtx) error
)

// TaskName is the task this bench registers and every arrival enqueues.
const TaskName = "spotlight.tasqueue"

// ErrWorkloadFailure is the attempt failure the handler returns when its coin comes up. Tasqueue
// treats it as a failed attempt, so the retry budget decides whether the job survives.
var ErrWorkloadFailure = errors.New("spotlight/tasqueue: attempt failed")

// panicProbe is the value the panic arm panics with: a string, so panic_test.go's parent process can
// find the mechanism in the child's output instead of asserting only that "something failed".
const panicProbe = "spotlight/tasqueue: handler panic probe"

// UnroutableTaskName is a task this bench never registers. A job enqueued for it is the
// unregistered-task shape: the server consumes it, finds no handler, and drops it.
const UnroutableTaskName = TaskName + ".unregistered"

// baselineSalt keys the workload's own coin stream, distinct from every other draw in the run so a
// change in one cannot shift another's stream.
const baselineSalt = 0x2545f4914f6cdd1d

func handler(runSeed int64, cfg Config, rec *recorder) func(payload []byte, jctx JobCtx) error {
	rng := rand.New(rand.NewPCG(uint64(runSeed)^baselineSalt, baselineSalt))
	var mu sync.Mutex
	return func(payload []byte, jctx JobCtx) error {
		rec.noteAttempt(jctx.Meta.ID)
		rec.noteEnter(jctx.Meta.ID)
		defer rec.noteExit(jctx.Meta.ID)
		mu.Lock()
		fail := rng.Float64() < float64(cfg.FailPct)/100
		mu.Unlock()
		if cfg.Panic {
			panic(panicProbe)
		}
		if cfg.ServiceMs > 0 {
			time.Sleep(time.Duration(cfg.ServiceMs) * time.Millisecond)
		}
		if cfg.SaveResult {
			if err := jctx.Save(payload); err != nil {
				return err
			}
		}
		if fail {
			return ErrWorkloadFailure
		}
		return nil
	}
}
