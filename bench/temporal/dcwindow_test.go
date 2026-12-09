package temporal

import (
	"context"
	"testing"
	"time"

	"go.temporal.io/server/common/dynamicconfig"
)

func pinsWith(v string) func(string) string {
	return func(k string) string {
		if k == PinsEnv {
			return v
		}
		return ""
	}
}

// The live-change instrument must parse strictly: a lift that does not apply would make every Part-A cell a
// no-op that reads as "no recovery", and a typo must not silently become a world with no window.
func TestParseDynamicWindow(t *testing.T) {
	cases := []struct {
		in      string
		wantAt  int64
		wantKey string
		wantVal any
	}{
		{"dc_window=history.persistenceMaxQPS/95000/6000", 95000, "history.persistenceMaxQPS", 6000},
		{"dc_window=history.persistenceMaxQPS/0/100", 0, "history.persistenceMaxQPS", 100},
		{"dc_window=frontend.enableReadFromES/5000/true", 5000, "frontend.enableReadFromES", true},
	}
	for _, tc := range cases {
		p, err := PinsFromEnv(pinsWith(tc.in))
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if len(p.DynamicWindows) != 1 {
			t.Fatalf("%s: want one window, got %d", tc.in, len(p.DynamicWindows))
		}
		w := p.DynamicWindows[0]
		if w.AtMs != tc.wantAt || w.Key != tc.wantKey || w.Value != tc.wantVal {
			t.Fatalf("%s: got %+v", tc.in, w)
		}
	}
	for _, bad := range []string{"dc_window=history.persistenceMaxQPS", "dc_window=history.persistenceMaxQPS/x/1",
		"dc_window=history.persistenceMaxQPS/1000/notavalue", "dc_window=/1000/1"} {
		if _, err := PinsFromEnv(pinsWith(bad)); err == nil {
			t.Fatalf("%q: want an error", bad)
		}
	}
}

// The window must change what the server reads, at the instant it names, and nowhere else.
func TestSwitchableDCAppliesAtTheWindow(t *testing.T) {
	key := dynamicconfig.MakeKey("history.persistenceMaxQPS")
	sys := &System{
		cfg: Config{DynamicWindows: []DynamicWindow{
			{AtMs: 50, Key: "history.persistenceMaxQPS", Value: 25},
			{AtMs: 150, Key: "history.persistenceMaxQPS", Value: 6000},
		}},
		dc:       &switchableDC{m: dynamicconfig.StaticClient{key: 6000}},
		runStart: time.Now(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { sys.runDynamicWindows(ctx); close(done) }()
	read := func() any {
		vs := sys.dc.GetValue(key)
		if len(vs) == 0 {
			return nil
		}
		return vs[0].Value
	}
	if got := read(); got != 6000 {
		t.Fatalf("before the first window: want 6000, got %v", got)
	}
	time.Sleep(80 * time.Millisecond)
	if got := read(); got != 25 {
		t.Fatalf("after 50ms: want 25, got %v", got)
	}
	<-done
	if got := read(); got != 6000 {
		t.Fatalf("after 150ms: want 6000, got %v", got)
	}
}
