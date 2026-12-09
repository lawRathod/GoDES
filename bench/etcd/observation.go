package etcd

// Sample is the node's own view at one instant, read from its status endpoint: who it believes leads, where its raft log is, and how much of that log is applied.
type Sample struct {
	AtMs             int64
	Leader           uint64
	Term             uint64
	Revision         int64
	RaftIndex        uint64
	RaftAppliedIndex uint64
}

// Observation is one run's record: what the client wrote and read back, and what the node said about itself while it happened.
type Observation struct {
	// Keys is every key the run wrote, in write order.
	Keys []string
	// Want and Got are the value written per key and what the node returned for it.
	Want map[string]string
	Got  map[string]string
	// Missing is the written keys that did not read back at all (the read errored or returned nothing).
	Missing []string
	// Revisions is the revision the node assigned each write, in write order.
	Revisions []int64
	// Samples is the node's own view, taken as the run progressed.
	Samples []Sample
	// StatusErrs is every read of the node that failed: a status call or a get.
	StatusErrs []string
	Alarms     []string
	AlarmRead  bool

	PutLatMs []int64
	// Offered is how many writes the run issued, and Declared how many it meant to.
	Offered  int
	Declared int
	// RaftIndex and RaftAppliedIndex are the node's final raft position. StatusRead distinguishes "the
	// node reported zero" from "the node was never asked".
	RaftIndex        uint64
	RaftAppliedIndex uint64
	DbSize           int64
	DbSizeInUse      int64
	StatusRead       bool
}
