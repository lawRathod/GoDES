package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"syscall"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// Code instrumented with the Antithesis Go SDK (github.com/antithesishq/antithesis-sdk-go) runs
// here unchanged. Without Antithesis's native library the SDK writes every assertion, setup
// signal and event as one JSON line to the file ANTITHESIS_SDK_LOCAL_OUTPUT names, which it opens
// during package init. The launcher points that variable at AntithesisOutput for every child, so
// the SDK holds an append-only /dev/null descriptor before any world exists; the runner finds that
// descriptor before the bubble and has the vfs interposer hand each write to the run instead of
// the kernel. The lines are kept as written, with the virtual time and the writing node, and
// decoded after the bubble, so the decoding allocates nothing inside the run.
//
// The SDK's random.GetRandom reads crypto/rand, which the overlay already feeds from the seed.
const (
	AntithesisOutputEnv = "ANTITHESIS_SDK_LOCAL_OUTPUT"
	// AntithesisOutput is a constant path, so the launch digest is the same in every process,
	// and a write the runner does not capture (the SDK's init lines, or a process with no
	// bubble) is discarded rather than kept on the host.
	AntithesisOutput = "/dev/null"
)

// propertyCheckPrefix names the checks the SDK's assertions become.
const propertyCheckPrefix = "property: "

// AntithesisRecord is one run's SDK evidence: the assertions it reported, the setup signal and
// the events, in virtual time.
type AntithesisRecord struct {
	Properties []PropertyRecord `json:"properties,omitempty"`
	// SetupMs is when lifecycle.SetupComplete was first called; nil when it never was.
	SetupMs   *int64           `json:"setup_ms,omitempty"`
	SetupNode string           `json:"setup_node,omitempty"`
	Events    []SDKEventRecord `json:"events,omitempty"`
	// Ignored counts the lines that are not assertions, setup or events, by their key:
	// antithesis_guidance, antithesis_error, antithesis_warning, and "malformed" for a line that
	// is not one JSON object with one key.
	Ignored map[string]int `json:"ignored,omitempty"`
}

// PropertyRecord is one SDK assertion in one run. The SDK reports an assertion only the first
// time it passes and the first time it fails in a process, so Reports is at most two per
// process; Reached, True and False are exact.
type PropertyRecord struct {
	ID       string `json:"id"`
	Message  string `json:"message,omitempty"` // only when it differs from ID
	Kind     string `json:"kind"`              // always | always_or_unreachable | sometimes | reachable | unreachable
	MustHit  bool   `json:"must_hit,omitempty"`
	Location string `json:"location,omitempty"`
	Reached  bool   `json:"reached"`
	True     bool   `json:"true,omitempty"`
	False    bool   `json:"false,omitempty"`
	Reports  int    `json:"reports"`
	// FirstFalse is the first report whose condition was false: for an Always, the failure.
	FirstFalse *PropertyReport `json:"first_false,omitempty"`
	// FirstTrue is the first report whose condition was true.
	FirstTrue *PropertyReport `json:"first_true,omitempty"`
}

// PropertyReport is one SDK report: when, on which node, and the details the call passed (with
// left and right for the numeric variants and each named boolean for the grouped ones).
type PropertyReport struct {
	AtMs    int64           `json:"at_ms"`
	Node    string          `json:"node,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
}

// SDKEventRecord is one lifecycle.SendEvent call.
type SDKEventRecord struct {
	Name    string          `json:"name"`
	AtMs    int64           `json:"at_ms"`
	Node    string          `json:"node,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
}

// sdkLine is one captured write.
type sdkLine struct {
	atMs int64
	node uint32
	p    []byte
}

// sdkCapture collects the SDK's writes for one arm. nil means the process has no SDK output
// descriptor (it does not import the SDK, or this is a stock build).
type sdkCapture struct {
	clock func() int64
	mu    sync.Mutex
	lines []sdkLine
}

// sinker is the part of the vfs interposer the capture needs.
type sinker interface {
	Sink(fd int, write func(node uint32, p []byte)) error
}

// attachSDK finds the SDK's output descriptor and routes its writes to a capture. It runs before
// the bubble. No descriptor is no capture; more than one append-only /dev/null descriptor is an
// error, because the runner could not tell which one the SDK writes.
// output is the captured host value of AntithesisOutputEnv.
func attachSDK(ip sinker, output string, clock func() int64) (*sdkCapture, error) {
	if ip == nil || output != AntithesisOutput {
		return nil, nil
	}
	fd, n := sdkOutputFD()
	switch {
	case n == 0:
		return nil, nil
	case n > 1:
		return nil, fmt.Errorf("runner: %d descriptors are append-only opens of %s; "+
			"cannot tell which one the Antithesis SDK writes", n, AntithesisOutput)
	}
	c := &sdkCapture{clock: clock}
	if err := ip.Sink(fd, c.write); err != nil {
		return nil, fmt.Errorf("runner: capturing the Antithesis SDK's output: %w", err)
	}
	return c, nil
}

// sdkFDLimit bounds the descriptor probe. The SDK opens its file during package init, when a test
// binary holds only a handful of descriptors.
const sdkFDLimit = 256

// sdkOutputFD finds the descriptors above stderr that are write-only, append-mode opens of
// /dev/null (the character device 1:3): the SDK opens its file with O_WRONLY|O_CREATE|O_APPEND.
// It returns the last match and the number of matches. A shell's `2>>/dev/null` is stderr and
// stays out. The probe is fstat and fcntl on a stack buffer, so it allocates nothing: it runs
// before every arm's bubble, where an allocation would move the heap the run starts from.
func sdkOutputFD() (fd, n int) {
	const devNull = 1<<8 | 3 // makedev(1, 3)
	for i := 3; i < sdkFDLimit; i++ {
		var st syscall.Stat_t
		if syscall.Fstat(i, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFCHR || st.Rdev != devNull {
			continue
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(i), syscall.F_GETFL, 0)
		if errno != 0 || flags&syscall.O_ACCMODE != syscall.O_WRONLY || flags&syscall.O_APPEND == 0 {
			continue
		}
		fd, n = i, n+1
	}
	return fd, n
}

// write is the sink. It runs on the SDK caller's goroutine inside the bubble, so it only copies.
func (c *sdkCapture) write(node uint32, p []byte) {
	l := sdkLine{atMs: c.clock(), node: node, p: append([]byte(nil), p...)}
	c.mu.Lock()
	c.lines = append(c.lines, l)
	c.mu.Unlock()
}

// record decodes the captured lines. nodeName maps the runtime's node index to its name.
func (c *sdkCapture) record(nodeName func(uint32) string) *AntithesisRecord {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	lines := c.lines
	c.mu.Unlock()
	return decodeSDK(lines, nodeName)
}

// sdkAssert is the antithesis_assert object the SDK writes.
type sdkAssert struct {
	Hit         bool   `json:"hit"`
	MustHit     bool   `json:"must_hit"`
	AssertType  string `json:"assert_type"`
	DisplayType string `json:"display_type"`
	Message     string `json:"message"`
	ID          string `json:"id"`
	Condition   bool   `json:"condition"`
	Location    struct {
		File string `json:"file"`
		Line int    `json:"begin_line"`
	} `json:"location"`
	Details json.RawMessage `json:"details"`
}

func decodeSDK(lines []sdkLine, nodeName func(uint32) string) *AntithesisRecord {
	rec := &AntithesisRecord{}
	props := map[string]*PropertyRecord{}
	ignore := func(key string) {
		if rec.Ignored == nil {
			rec.Ignored = map[string]int{}
		}
		rec.Ignored[key]++
	}
	name := func(node uint32) string {
		if node == 0 || nodeName == nil {
			return ""
		}
		return nodeName(node)
	}
	for _, l := range lines {
		// One write is one line in the SDK, but split anyway: a writer may batch.
		for _, raw := range bytes.Split(l.p, []byte("\n")) {
			if len(bytes.TrimSpace(raw)) == 0 {
				continue
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(raw, &obj); err != nil || len(obj) != 1 {
				ignore("malformed")
				continue
			}
			for key, body := range obj {
				switch key {
				case "antithesis_sdk":
					// The version line; it is written at init, so normally not captured.
				case "antithesis_assert":
					var a sdkAssert
					if err := json.Unmarshal(body, &a); err != nil {
						ignore("malformed")
						continue
					}
					notePropertyReport(props, a, l.atMs, name(l.node))
				case "antithesis_setup":
					if rec.SetupMs == nil {
						at := l.atMs
						rec.SetupMs, rec.SetupNode = &at, name(l.node)
					}
				case "antithesis_guidance", "antithesis_error", "antithesis_warning":
					ignore(key)
				default:
					rec.Events = append(rec.Events, SDKEventRecord{
						Name: key, AtMs: l.atMs, Node: name(l.node), Details: compactJSON(body),
					})
				}
			}
		}
	}
	for _, p := range props {
		rec.Properties = append(rec.Properties, *p)
	}
	sort.Slice(rec.Properties, func(i, j int) bool { return rec.Properties[i].ID < rec.Properties[j].ID })
	if len(rec.Properties) == 0 && rec.SetupMs == nil && len(rec.Events) == 0 && len(rec.Ignored) == 0 {
		return nil
	}
	return rec
}

// propertyKind maps the SDK's display type to the property kind. The numeric and grouped
// variants (AlwaysGreaterThan, SometimesAll, ...) report the plain Always or Sometimes display.
func propertyKind(a sdkAssert) string {
	switch a.DisplayType {
	case "Always":
		return "always"
	case "AlwaysOrUnreachable":
		return "always_or_unreachable"
	case "Sometimes":
		return "sometimes"
	case "Reachable":
		return "reachable"
	case "Unreachable":
		return "unreachable"
	}
	// AssertRaw lets a caller name its own display; fall back on the assertion type.
	switch {
	case a.AssertType == "always" && a.MustHit:
		return "always"
	case a.AssertType == "always":
		return "always_or_unreachable"
	case a.AssertType == "sometimes":
		return "sometimes"
	case a.AssertType == "reachability" && a.MustHit:
		return "reachable"
	default:
		return "unreachable"
	}
}

func notePropertyReport(props map[string]*PropertyRecord, a sdkAssert, atMs int64, node string) {
	id := a.ID
	if id == "" {
		id = a.Message
	}
	p := props[id]
	if p == nil {
		p = &PropertyRecord{ID: id, Kind: propertyKind(a), MustHit: a.MustHit}
		if a.Message != id {
			p.Message = a.Message
		}
		if a.Location.File != "" {
			p.Location = fmt.Sprintf("%s:%d", a.Location.File, a.Location.Line)
		}
		props[id] = p
	}
	// hit=false is a catalog entry: the assertion exists but this report is not a run of it.
	if !a.Hit {
		return
	}
	p.Reached = true
	p.Reports++
	report := &PropertyReport{AtMs: atMs, Node: node, Details: compactJSON(a.Details)}
	if a.Condition {
		p.True = true
		if p.FirstTrue == nil {
			p.FirstTrue = report
		}
	} else {
		p.False = true
		if p.FirstFalse == nil {
			p.FirstFalse = report
		}
	}
}

func compactJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return nil
	}
	return b.Bytes()
}

// propertyVerdicts judges one run. Always and AlwaysOrUnreachable fail when false and
// Unreachable fails when reached. Whether a Sometimes was ever true, or a must-hit assertion ever
// reached, is a question about many seeds (SummarizeProperties), so one seed records NA for it.
func propertyVerdicts(rec *AntithesisRecord) []Verdict {
	if rec == nil {
		return nil
	}
	out := make([]Verdict, 0, len(rec.Properties))
	for _, p := range rec.Properties {
		v := Verdict{Name: propertyCheckPrefix + p.ID}
		switch p.Kind {
		case "always", "always_or_unreachable":
			switch {
			case p.False:
				v.State, v.Detail = Fail, "false "+reportText(p.FirstFalse)
			case p.Reached:
				v.State, v.Detail = Pass, "always true"
			default:
				v.State, v.Detail = Na, "not reached in this run"
			}
		case "unreachable":
			if p.Reached {
				v.State, v.Detail = Fail, "reached "+reportText(firstReport(p))
			} else {
				v.State, v.Detail = Pass, "not reached"
			}
		case "sometimes":
			switch {
			case p.True:
				v.State, v.Detail = Pass, "true "+reportText(p.FirstTrue)
			case p.Reached:
				v.State, v.Detail = Na, "reached but never true in this run; judged across seeds"
			default:
				v.State, v.Detail = Na, "not reached in this run; judged across seeds"
			}
		default: // reachable
			if p.Reached {
				v.State, v.Detail = Pass, "reached "+reportText(firstReport(p))
			} else {
				v.State, v.Detail = Na, "not reached in this run; judged across seeds"
			}
		}
		out = append(out, v)
	}
	return out
}

func firstReport(p PropertyRecord) *PropertyReport {
	switch {
	case p.FirstTrue == nil:
		return p.FirstFalse
	case p.FirstFalse == nil || p.FirstTrue.AtMs <= p.FirstFalse.AtMs:
		return p.FirstTrue
	default:
		return p.FirstFalse
	}
}

func reportText(r *PropertyReport) string {
	if r == nil {
		return ""
	}
	s := fmt.Sprintf("at %dms", r.AtMs)
	if r.Node != "" {
		s += " on " + r.Node
	}
	if len(r.Details) > 0 {
		s += ": " + string(r.Details)
	}
	return s
}

// setupPhase is the setup interval lifecycle.SetupComplete closed, as a record phase.
func setupPhase(rec *AntithesisRecord) []Phase {
	if rec == nil || rec.SetupMs == nil {
		return nil
	}
	return []Phase{{Name: "setup", StartMs: 0, EndMs: *rec.SetupMs}}
}

// PropertySummary is one SDK assertion across the seeds of a test or sweep.
type PropertySummary struct {
	ID      string
	Kind    string
	MustHit bool
	// Seeds is the number of runs that knew the assertion (reached it, or listed it in a catalog).
	Seeds   int
	Reached int // runs that reached it
	True    int // runs where it was true at least once
	False   int // runs where it was false at least once
}

// SummarizeProperties folds runs' SDK evidence by assertion, ordered by kind then ID.
func SummarizeProperties(runs []*AntithesisRecord) []PropertySummary {
	byID := map[string]*PropertySummary{}
	for _, r := range runs {
		if r == nil {
			continue
		}
		for _, p := range r.Properties {
			s := byID[p.ID]
			if s == nil {
				s = &PropertySummary{ID: p.ID, Kind: p.Kind, MustHit: p.MustHit}
				byID[p.ID] = s
			}
			s.Seeds++
			if p.Reached {
				s.Reached++
			}
			if p.True {
				s.True++
			}
			if p.False {
				s.False++
			}
		}
	}
	out := make([]PropertySummary, 0, len(byID))
	for _, s := range byID {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Failure is why the property fails across the seeds, or "". A false Always or a reached
// Unreachable already failed its own seed and fails here too.
func (s PropertySummary) Failure(seeds int) string {
	switch s.Kind {
	case "always", "always_or_unreachable":
		if s.False > 0 {
			return fmt.Sprintf("false in %d of %d seeds", s.False, seeds)
		}
		if s.MustHit && s.Reached == 0 {
			return fmt.Sprintf("never reached in %d seeds", seeds)
		}
	case "unreachable":
		if s.Reached > 0 {
			return fmt.Sprintf("reached in %d of %d seeds", s.Reached, seeds)
		}
	case "sometimes":
		if s.True == 0 {
			return fmt.Sprintf("never true in %d seeds (reached in %d)", seeds, s.Reached)
		}
	case "reachable":
		if s.Reached == 0 {
			return fmt.Sprintf("never reached in %d seeds", seeds)
		}
	}
	return ""
}

// PropertyTable is the human summary of SummarizeProperties over seeds runs.
func PropertyTable(sums []PropertySummary, seeds int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-22s %13s %10s  (%d seeds)\n", "property", "seeds reached", "seeds true", seeds)
	for _, s := range sums {
		line := fmt.Sprintf("  %-20s %13d %10d  %s", s.Kind, s.Reached, s.True, s.ID)
		if f := s.Failure(seeds); f != "" {
			line += "  FAIL: " + f
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// sdkNodeName is the capture's node-name lookup: the runtime's node table.
func sdkNodeName(index uint32) string { return rtseam.NodeNameAt(index) }

// sdkTimelineEvents puts the SDK's events and each assertion's first failure on the timeline.
// The setup signal is already a phase, so it appears there as phase.begin and phase.end.
func sdkTimelineEvents(rec *AntithesisRecord) []timelineEvent {
	if rec == nil {
		return nil
	}
	var out []timelineEvent
	for _, e := range rec.Events {
		out = append(out, timelineEvent{Type: "event", AtMs: e.AtMs, Kind: "sdk.event", Name: e.Name, Node: e.Node})
	}
	for _, p := range rec.Properties {
		var r *PropertyReport
		switch p.Kind {
		case "always", "always_or_unreachable":
			r = p.FirstFalse
		case "unreachable":
			r = firstReport(p)
		}
		if r != nil {
			out = append(out, timelineEvent{Type: "event", AtMs: r.AtMs, Kind: "property.fail", Name: p.ID, Node: r.Node})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AtMs != out[j].AtMs {
			return out[i].AtMs < out[j].AtMs
		}
		return out[i].Name < out[j].Name
	})
	return out
}
