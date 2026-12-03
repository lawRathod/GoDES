package fake

import "testing"

// TestSniffFrame is the HTTP/2 first-frame approximation table test.
func TestSniffFrame(t *testing.T) {
	// frame builds a 9-byte HTTP/2 frame header with the given type byte.
	frame := func(typ byte) []byte {
		b := make([]byte, 9)
		b[3] = typ // frame type occupies byte 3
		return b
	}
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", nil, "partial"},
		{"short", []byte("hello"), "partial"},
		{"preface", []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"), "preface"},
		{"preface-trimmed", []byte("PRI * HTTP/2.0"), "preface"},
		{"data", frame(0x0), "DATA"},
		{"headers", frame(0x1), "HEADERS"},
		{"priority", frame(0x2), "PRIORITY"},
		{"rst-stream", frame(0x3), "RST_STREAM"},
		{"settings", frame(0x4), "SETTINGS"},
		{"push-promise", frame(0x5), "PUSH_PROMISE"},
		{"ping", frame(0x6), "PING"},
		{"goaway", frame(0x7), "GOAWAY"},
		{"window-update", frame(0x8), "WINDOW_UPDATE"},
		{"continuation", frame(0x9), "CONTINUATION"},
		{"unknown-type", frame(0xA), "unknown"},
		{"non-zero-first-byte", []byte("GET / HTTP/1.1\r\n"), "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sniffFrame(tt.data); got != tt.want {
				t.Errorf("sniffFrame(%q) = %q, want %q", tt.data, got, tt.want)
			}
		})
	}
}
