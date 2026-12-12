package runner

import (
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
)

// pinsEnv is the one variable a pin is declared with, on the command line and in a sweep alike.
const pinsEnv = "DSTPIN"

// pinsFileEnv names the pin files a run draws its world from: a comma-separated path list, in the order the files are applied.
const pinsFileEnv = "DSTPINFILE"

// pinsHelpEnv turns a bench into a LISTING of its pinnable knobs (the `-pins` flag), like DSTWORLDS does for
// worlds: the answer needs no bubble, because it is a property of the config struct plus one seed's draw.
const pinsHelpEnv = "DSTPINS"

// Pin is one forced world knob: `Name=Value`, exactly as written on the command line.
type Pin struct {
	Name  string
	Value string
}

// ParsePins reads a pin specification: `puts=50`, `puts=50,every_ms=1`, or the empty string.
func ParsePins(spec string) ([]Pin, error) {
	var out []Pin
	seen := map[string]bool{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, ok := strings.Cut(part, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		switch {
		case !ok:
			return nil, fmt.Errorf("runner: pin %q is not name=value", part)
		case name == "":
			return nil, fmt.Errorf("runner: pin %q has no knob name", part)
		case value == "":
			return nil, fmt.Errorf("runner: pin %q has no value (use %s=%s<value>)", part, name, name)
		case seen[name]:
			return nil, fmt.Errorf("runner: pin %q appears twice; one value per knob", name)
		}
		seen[name] = true
		out = append(out, Pin{Name: name, Value: value})
	}
	return out, nil
}

// Pins is the world pins declared for this run: the files named by DSTPINFILE first, then DSTPIN on top of
// them. A runner-owned pin (the cpu.* rates) is not a world knob, so it is left out; cpuModel reads it.
//
// Inside a synctest bubble Pins answers from the snapshot Drive captured before
// the bubble: a bench's SampleConfig calls ApplyPins from inside it, and the
// host's DSTPIN is not visible there.
func Pins() ([]Pin, error) {
	var all []Pin
	var err error
	if b := activeBubble.Load(); b != nil {
		all, err = b.host.pins, b.host.pinsErr
	} else {
		all, err = allPins()
	}
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for _, p := range all {
		if !isRunnerPin(p.Name) {
			out = append(out, p)
		}
	}
	return out, nil
}

// allPins is every declared pin, world and runner-owned alike, read from the
// host. It must run outside a bubble; Pins uses the snapshot there.
func allPins() ([]Pin, error) {
	return pinsFrom(hostGetenv(pinsEnv), hostGetenv(pinsFileEnv))
}

// pinsFrom applies the pin files first, then the inline spec on top.
func pinsFrom(spec, files string) ([]Pin, error) {
	fromFiles, err := filePins(files)
	if err != nil {
		return nil, err
	}
	fromEnv, err := ParsePins(spec)
	if err != nil {
		return nil, err
	}
	return overlayPins(fromFiles, fromEnv), nil
}

// filePins reads the pin files DSTPINFILE names, in order: a later file overrides an earlier one.
func filePins(spec string) ([]Pin, error) {
	var out []Pin
	for _, path := range strings.Split(spec, ",") {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		ps, err := parsePinFile(path)
		if err != nil {
			return nil, err
		}
		out = overlayPins(out, ps)
	}
	return out, nil
}

// parsePinFile reads one pin file. The format is deliberately the DSTPIN format, one entry per line, so there
// is one vocabulary for a pin however it is written down.
func parsePinFile(path string) ([]Pin, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("runner: pin file %s: %w", path, err)
	}
	var lines []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	ps, err := ParsePins(strings.Join(lines, ","))
	if err != nil {
		return nil, fmt.Errorf("runner: pin file %s: %w", path, err)
	}
	return ps, nil
}

// overlayPins applies over on top of base: a knob named in both takes over's value and keeps base's position,
// so a run's `pinned=` list reads in the order the world was written rather than in override order.
func overlayPins(base, over []Pin) []Pin {
	out := make([]Pin, len(base), len(base)+len(over))
	copy(out, base)
	for _, p := range over {
		replaced := false
		for i := range out {
			if out[i].Name == p.Name {
				out[i] = p
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, p)
		}
	}
	return out
}

// PinNames lists the knobs this run forced -- the `pinned` array on the record row, so a reader never
// assumes a world was entirely drawn.
func PinNames() []string {
	ps, err := Pins()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(ps))
	for _, p := range ps {
		names = append(names, p.Name)
	}
	return names
}

// ---- generic application, so every bench gets pinning from one line ----

// snake renders a Go field name as the knob name a pin uses: ValueBytes -> value_bytes, EveryMs -> every_ms.
func snake(field string) string {
	var b strings.Builder
	for i, r := range field {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// pinnableFields lists the fields a pin can set: exported, and a scalar a command line can carry. A slice or a
// struct (temporal's Restarts, a nested config) is not pinnable by name and is not offered.
func pinnableFields(world any) map[string]int {
	out := map[string]int{}
	v := reflect.ValueOf(world)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return out
	}
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64, reflect.Float64, reflect.String, reflect.Bool:
			out[snake(f.Name)] = i
		}
	}
	return out
}

// Pinnable lists the knob names a bench's world exposes, in declaration order. It is what `-pins` prints, so a
// user learns the vocabulary from the bench instead of from its source.
func Pinnable(world any) []string {
	v := reflect.ValueOf(world)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}
	t := v.Type()
	var out []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64, reflect.Float64, reflect.String, reflect.Bool:
			out = append(out, snake(f.Name))
		}
	}
	return out
}

func ApplyPins(world any) ([]string, error) {
	ps, err := Pins()
	if err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, nil
	}
	v := reflect.ValueOf(world)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return nil, fmt.Errorf("runner: ApplyPins needs a pointer to a world struct")
	}
	fields := pinnableFields(world)
	var applied []string
	for _, p := range ps {
		idx, ok := fields[p.Name]
		if !ok {
			return nil, fmt.Errorf("runner: unknown pin %q (this bench pins: %s)", p.Name, strings.Join(Pinnable(world), ", "))
		}
		f := v.Elem().Field(idx)
		if err := setScalar(f, p.Name, p.Value); err != nil {
			return nil, err
		}
		applied = append(applied, p.Name)
	}
	return applied, nil
}

// setScalar parses value into the field's own type. A pin is a command-line string, so the refusal has to say
// what the field wanted rather than surfacing a strconv error.
func setScalar(f reflect.Value, name, value string) error {
	switch f.Kind() {
	case reflect.Int, reflect.Int64:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("runner: pin %s=%q is not an integer", name, value)
		}
		f.SetInt(n)
	case reflect.Uint, reflect.Uint64:
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return fmt.Errorf("runner: pin %s=%q is not a non-negative integer", name, value)
		}
		f.SetUint(n)
	case reflect.Float64:
		x, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("runner: pin %s=%q is not a number", name, value)
		}
		f.SetFloat(x)
	case reflect.String:
		f.SetString(value)
	case reflect.Bool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("runner: pin %s=%q is not a boolean", name, value)
		}
		f.SetBool(b)
	}
	return nil
}

// VerifyPins is the gate that keeps a pin from being a claim the build did not honour: for every declared pin, the bench's world must ALREADY carry that value.
func VerifyPins(world any) error {
	ps, err := Pins()
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return nil
	}
	v := reflect.ValueOf(world)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	fields := pinnableFields(world)
	for _, p := range ps {
		idx, ok := fields[p.Name]
		if !ok {
			return fmt.Errorf("runner: pin %q is not a knob of this bench (pins: %s)",
				p.Name, strings.Join(Pinnable(world), ", "))
		}
		var got string
		switch f := v.Field(idx); f.Kind() {
		case reflect.Int, reflect.Int64:
			got = strconv.FormatInt(f.Int(), 10)
		case reflect.Uint, reflect.Uint64:
			got = strconv.FormatUint(f.Uint(), 10)
		case reflect.Float64:
			got = strconv.FormatFloat(f.Float(), 'g', -1, 64)
		case reflect.String:
			got = f.String()
		case reflect.Bool:
			got = strconv.FormatBool(f.Bool())
		}
		if got != p.Value {
			return fmt.Errorf("runner: pin %s=%s was declared but the world carries %s=%s: this bench does not apply "+
				"its pins (call runner.ApplyPins at the end of SampleConfig)", p.Name, p.Value, p.Name, got)
		}
	}
	return nil
}

// PinsHelp renders a bench's vocabulary for `-pins`: one line per knob with the value a seed draws.
func PinsHelp(bench string, world any) string {
	var sb strings.Builder
	sb.WriteString("pins " + bench + " (knob=value drawn for seed 1; force one with -pin knob=value)\n")
	v := reflect.ValueOf(world)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	for _, name := range Pinnable(world) {
		idx := pinnableFields(world)[name]
		var val string
		switch f := v.Field(idx); f.Kind() {
		case reflect.Int, reflect.Int64:
			val = strconv.FormatInt(f.Int(), 10)
		case reflect.Uint, reflect.Uint64:
			val = strconv.FormatUint(f.Uint(), 10)
		case reflect.Float64:
			val = strconv.FormatFloat(f.Float(), 'g', -1, 64)
		case reflect.String:
			val = f.String()
		case reflect.Bool:
			val = strconv.FormatBool(f.Bool())
		}
		fmt.Fprintf(&sb, "  %-24s %s\n", name, val)
	}
	return sb.String()
}
