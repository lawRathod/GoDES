package core

// FrontierEventKind classifies a frontier entry for traceability and diagnostics.
type FrontierEventKind uint8

const (
	// KindCallback is the default for events scheduled via ScheduleAt / ScheduleIn.
	KindCallback FrontierEventKind = iota
	KindTask
)

// ScheduleOptions is the optional per-event metadata accepted by ScheduleAtEx and ScheduleInEx.
type ScheduleOptions struct {
	TaskID TaskID

	// Kind classifies the event for tracing. Defaults to KindCallback.
	Kind FrontierEventKind

	// ComponentID is an opaque string tag (e.g., a component name) for
	// diagnostics. No structure is enforced; empty by default.
	ComponentID string

	Name string
}
