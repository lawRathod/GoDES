package fake

import "bytes"

// sniffFrame classifies a transport write payload by its first frame.
func sniffFrame(data []byte) string {
	if len(data) >= 9 && data[0] == 0 {
		switch data[3] {
		case 0x0:
			return "DATA"
		case 0x1:
			return "HEADERS"
		case 0x2:
			return "PRIORITY"
		case 0x3:
			return "RST_STREAM"
		case 0x4:
			return "SETTINGS"
		case 0x5:
			return "PUSH_PROMISE"
		case 0x6:
			return "PING"
		case 0x7:
			return "GOAWAY"
		case 0x8:
			return "WINDOW_UPDATE"
		case 0x9:
			return "CONTINUATION"
		}
		return "unknown"
	}
	if len(data) < 9 {
		return "partial"
	}
	if bytes.HasPrefix(data, []byte("PRI * HTTP/2.0")) {
		return "preface"
	}
	return "unknown"
}
