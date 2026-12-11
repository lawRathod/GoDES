package fake

// TransportObserver receives one WriteObs per successful FakeConn.Write.
type TransportObserver interface {
	OnWrite(obs WriteObs)
}

// DropObserver is the delivery-side counterpart of TransportObserver: it is told about a message the network policy DROPPED.
type DropObserver interface {
	OnDrop(obs DropObs)
}

// DropObs describes one dropped message.
type DropObs struct {
	// Conn and Peer are the endpoint labels of the connection the message was written to, in the same
	// form WriteObs uses, so a drop and a write can be counted on the same link.
	Conn string
	Peer string
	// Len is the payload length in bytes.
	Len int
	// TsMs is the timestamp in milliseconds, as in WriteObs.
	TsMs int64
}

// WriteObs describes one transport write.
type WriteObs struct {
	// Conn is the local endpoint label of the connection.
	Conn string
	// Peer is the remote endpoint label of the connection.
	Peer string
	// ConnSeq is the per-connection monotonic write sequence, starting
	// at 1 for the first write.
	ConnSeq uint64
	// Len is the payload length in bytes.
	Len int
	// Queued is the number of deliveries queued behind this write on the
	// FIFO delivery path.
	Queued int
	TsMs   int64
	Frame  string
}

type LatencyObserver interface {
	// OnLatency is called once per message whose delivery carried a positive latency, after the delay is
	// scheduled and never while holding the connection's locks.
	OnLatency(obs LatencyObs)
}

// LatencyObs describes one delayed delivery.
type LatencyObs struct {
	// Conn and Peer are the endpoint labels of the connection the message was written to, in the same form
	// WriteObs and DropObs use, so writes, drops and delays can be counted on the same link.
	Conn string
	Peer string
	// DelayMs is the latency applied to this message, in milliseconds.
	DelayMs int64
	// TsMs is the timestamp in milliseconds, as in WriteObs.
	TsMs int64
}

// DialObserver receives one DialObs per DialContext attempt, including one the
// policy refuses or blackholes. It is how a timeline counts reconnect churn.
type DialObserver interface {
	OnDial(DialObs)
}

// DialObs describes one connect attempt.
type DialObs struct {
	// Node is the simulated node of the dialing goroutine, "" for the harness.
	Node string
	// Peer is the address the dial named.
	Peer string
	// TsMs is the timestamp in milliseconds, as in WriteObs. Every attempt
	// is counted, including a refused or blackholed one.
	TsMs int64
}

// ResetObserver receives one ResetObs per connection pair a scheduled reset or
// a node crash cut, not once per endpoint.
type ResetObserver interface {
	OnReset(ResetObs)
}

// ResetObs describes one reset.
type ResetObs struct {
	// Link is the endpoint pair, in the "<conn> -> <peer>" form the other
	// observations use.
	Link string
	// From and To are the simulated nodes of the resetting endpoint and its
	// peer, "" for the harness.
	From string
	To   string
	// TsMs is the timestamp in milliseconds, as in WriteObs.
	TsMs int64
}
