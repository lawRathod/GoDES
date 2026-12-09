package temporal

import (
	"context"
	"testing"

	"go.temporal.io/sdk/testsuite"
)

func TestFailOnceActivityFailsInTheTestEnvironment(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestActivityEnvironment()
	env.RegisterActivity(FailOnceActivity)
	if _, err := env.ExecuteActivity(FailOnceActivity, int64(1)); err == nil {
		t.Fatal("the first execution returned no error, so the `fail` vocabulary cannot express what it documents")
	} else {
		t.Logf("first execution error (want a RETRYABLE application error): %v", err)
	}
}

func TestSleepActivityReportsItsOwnDuration(t *testing.T) {
	ms, err := SleepActivity(context.Background(), 5)
	if err != nil {
		t.Fatalf("SleepActivity: %v", err)
	}
	if ms < 5 {
		t.Fatalf("SleepActivity reported %dms for a 5ms sleep", ms)
	}
}
