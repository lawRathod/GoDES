package temporal

import (
	"fmt"
	"time"

	"github.com/lawRathod/GoDES/seed"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// FanoutWorkflow starts `children` child workflows, waits for all of them, and reports how many completed.
func FanoutWorkflow(ctx workflow.Context, children, ms, s2sMs int64) (int64, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    10 * time.Second,
		RetryPolicy:            nil, // default: retried, so a lost completion is not a child failure
	})
	childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowExecutionTimeout: 30 * time.Second,
	})
	var done int64
	for i := int64(0); i < children; i++ {
		fut := workflow.ExecuteChildWorkflow(childCtx, FanoutChildWorkflow, ms, s2sMs)
		// Wait for the child to START before starting the next one: a parent that fires all its
		// children in one workflow task would exercise the batching path instead of the lifecycle.
		var childWE workflow.Execution
		if err := fut.GetChildWorkflowExecution().Get(ctx, &childWE); err != nil {
			return done, err
		}
		var out int64
		if err := fut.Get(ctx, &out); err != nil {
			return done, err
		}
		done++
	}
	return done, nil
}

// FanoutChildWorkflow runs one activity and returns its duration.
func FanoutChildWorkflow(ctx workflow.Context, ms, s2sMs int64) (int64, error) {
	opts := workflow.ActivityOptions{
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    10 * time.Second,
		RetryPolicy:            nil,
	}
	if s2sMs > 0 {
		// A child's activity is its own task and can be destroyed in the queue like any other; carrying the
		// world's deadline here is what lets the parallel half of the loss law be tested at all.
		opts.ScheduleToStartTimeout = time.Duration(s2sMs) * time.Millisecond
	}
	ctx = workflow.WithActivityOptions(ctx, opts)
	var out int64
	err := workflow.ExecuteActivity(ctx, SleepActivity, ms).Get(ctx, &out)
	return out, err
}

// registerFanout registers the parent, the child and the activity they share.
func registerFanout(r worker.Registry) {
	r.RegisterWorkflow(FanoutWorkflow)
	r.RegisterWorkflow(FanoutChildWorkflow)
	r.RegisterActivity(SleepActivity)
}

// fanoutSubstream is arrival i's own child-count draw, so one arrival cannot move another's shape.
func fanoutSubstream(runSeed int64, i int) seed.RNG {
	return seed.NewSubstreamRNG(uint64(runSeed), fmt.Sprintf("temporal.fanout.%d", i))
}

// NestedWorkflow starts `children` child workflows, each of which starts `grandchildren` of its own, each of which runs one activity.
func NestedWorkflow(ctx workflow.Context, children, grandchildren, ms, s2sMs int64) (int64, error) {
	childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowExecutionTimeout: 30 * time.Second,
	})
	var done int64
	for i := int64(0); i < children; i++ {
		fut := workflow.ExecuteChildWorkflow(childCtx, NestedChildWorkflow, grandchildren, ms, s2sMs)
		var childWE workflow.Execution
		if err := fut.GetChildWorkflowExecution().Get(ctx, &childWE); err != nil {
			return done, err
		}
		var out int64
		if err := fut.Get(ctx, &out); err != nil {
			return done, err
		}
		done += out
	}
	return done, nil
}

// NestedChildWorkflow starts `grandchildren` each running one activity, and returns how many completed.
func NestedChildWorkflow(ctx workflow.Context, grandchildren, ms, s2sMs int64) (int64, error) {
	opts := workflow.ChildWorkflowOptions{WorkflowExecutionTimeout: 30 * time.Second}
	ctx = workflow.WithChildOptions(ctx, opts)
	var done int64
	for i := int64(0); i < grandchildren; i++ {
		fut := workflow.ExecuteChildWorkflow(ctx, FanoutChildWorkflow, ms, s2sMs)
		var out int64
		if err := fut.Get(ctx, &out); err != nil {
			return done, err
		}
		done++
	}
	return done, nil
}

// registerNested registers the two-level behaviour and the leaf the grandchildren share.
func registerNested(r worker.Registry) {
	r.RegisterWorkflow(NestedWorkflow)
	r.RegisterWorkflow(NestedChildWorkflow)
	r.RegisterWorkflow(FanoutChildWorkflow)
	r.RegisterActivity(SleepActivity)
}
