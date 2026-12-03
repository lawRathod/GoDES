package core

// TaskID is the stable identity of a scheduled event.
type TaskID uint64

// TaskHandle is a cancellation-capable reference to a scheduled event.
type TaskHandle struct {
	id TaskID
}

// ID returns the underlying TaskID. Stable across re-runs with the same seed.
func (h TaskHandle) ID() TaskID { return h.id }

// NewTaskHandle creates a TaskHandle from a TaskID.
func NewTaskHandle(id TaskID) TaskHandle { return TaskHandle{id: id} }
