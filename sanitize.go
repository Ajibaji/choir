package main

import (
	"strings"
	"unicode/utf8"
)

// escapeLen inspects an escape sequence starting at s[i] == '\033'.
// It returns the byte length to consume, whether it is an SGR sequence
// (\033[...m), and whether the sequence was properly terminated.
func escapeLen(s string, i int) (length int, isSGR bool, complete bool) {
	if i+1 >= len(s) {
		return 1, false, false
	}
	switch s[i+1] {
	case '[': // CSI: \033[ params/intermediates final
		j := i + 2
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
			j++
		}
		if j >= len(s) {
			return len(s) - i, false, false
		}
		if s[j] >= 0x40 && s[j] <= 0x7e {
			return j + 1 - i, s[j] == 'm', true
		}
		return j - i, false, false

	case ']', 'P', 'X', '^', '_': // OSC (BEL or ST) and DCS/SOS/PM/APC (ST)
		allowBEL := s[i+1] == ']'
		j := i + 2
		for j < len(s) {
			if allowBEL && s[j] == '\a' {
				return j + 1 - i, false, true
			}
			if s[j] == '\033' && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2 - i, false, true
			}
			j++
		}
		return len(s) - i, false, false

	default:
		if s[i+1] >= 0x20 && s[i+1] <= 0x2f { // nF: intermediates + final
			j := i + 2
			for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
				j++
			}
			if j >= len(s) {
				return len(s) - i, false, false
			}
			if s[j] >= 0x30 && s[j] <= 0x7e {
				return j + 1 - i, false, true
			}
			return j - i, false, false
		}
		if s[i+1] >= 0x30 && s[i+1] <= 0x7e { // 2-byte escape
			return 2, false, true
		}
		return 1, false, false
	}
}

// sanitizeLine strips terminal control sequences and control characters from a
// single output line.
//
// Behaviour:
//   - Carriage returns: drops trailing \r, then keeps only text after the last \r.
//   - Backspace (\b): deletes the previous visible rune (if any).
//   - CSI (\033[...final): keeps SGR (...m) only when keepColour is true; drops all others.
//   - OSC (\033]...BEL|ST), DCS/SOS/PM/APC, charset/2-byte escapes, and unfinished escapes: dropped.
//   - Tab (\t): expanded to 4 spaces; other C0/C1 controls and DEL: dropped.
func sanitizeLine(s string, keepColour bool) string {
	s = strings.TrimRight(s, "\r")
	if idx := strings.LastIndexByte(s, '\r'); idx >= 0 {
		s = s[idx+1:]
	}

	type span struct{ start, end int }
	out := make([]byte, 0, len(s))
	var vis []span

	appendVisible := func(b string) {
		start := len(out)
		out = append(out, b...)
		vis = append(vis, span{start, len(out)})
	}

	for i := 0; i < len(s); {
		b := s[i]
		if b == '\033' {
			l, isSGR, complete := escapeLen(s, i)
			if complete && isSGR && keepColour {
				out = append(out, s[i:i+l]...)
			}
			i += l
			continue
		}
		if b == '\b' {
			if len(vis) > 0 {
				last := vis[len(vis)-1]
				vis = vis[:len(vis)-1]
				out = append(out[:last.start], out[last.end:]...)
			}
			i++
			continue
		}
		if b == '\t' {
			for k := 0; k < 4; k++ {
				appendVisible(" ")
			}
			i++
			continue
		}
		if b < 0x20 || b == 0x7f {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r >= 0x80 && r <= 0x9f {
			i += size
			continue
		}
		appendVisible(s[i : i+size])
		i += size
	}
	return string(out)
}

// sanitizeTitle strips all escape sequences and control characters from a title
// and collapses it to a single line.
func sanitizeTitle(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(sanitizeLine(s, false))
}
