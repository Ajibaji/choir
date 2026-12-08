package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSanitizeLine(t *testing.T) {
	tests := []struct {
		name       string
		in         string
		keepColour bool
		want       string
	}{
		{
			name: "progress carriage return",
			in:   "progress 10%\rprogress 100%",
			want: "progress 100%",
		},
		{
			name: "trailing crlf / cr",
			in:   "hello world\r",
			want: "hello world",
		},
		{
			name: "multiple carriage returns",
			in:   "first\rsecond\rthird\r",
			want: "third",
		},
		{
			name: "backspace deletes previous visible rune",
			in:   "abc\bd",
			want: "abd",
		},
		{
			name:       "backspace preserves preceding SGR",
			in:         "\033[31ma\bb\033[0m",
			keepColour: true,
			want:       "\033[31mb\033[0m",
		},
		{
			name: "backspace on empty line",
			in:   "\b\bhi",
			want: "hi",
		},
		{
			name: "backspace unicode rune",
			in:   "hé\bx",
			want: "hx",
		},
		{
			name:       "clear screen dropped",
			in:         "\033[2Jcleared",
			keepColour: true,
			want:       "cleared",
		},
		{
			name:       "scroll region reset dropped",
			in:         "before\033[rafter",
			keepColour: true,
			want:       "beforeafter",
		},
		{
			name:       "alt screen toggle dropped",
			in:         "\033[?1049hhello\033[?1049l",
			keepColour: true,
			want:       "hello",
		},
		{
			name:       "SGR kept when keepColour is true",
			in:         "\033[31mred\033[0m",
			keepColour: true,
			want:       "\033[31mred\033[0m",
		},
		{
			name:       "SGR stripped when keepColour is false",
			in:         "\033[31mred\033[0m",
			keepColour: false,
			want:       "red",
		},
		{
			name:       "OSC 8 hyperlink keeps visible text",
			in:         "\033]8;;https://example.com\033\\click\033]8;;\033\\",
			keepColour: true,
			want:       "click",
		},
		{
			name:       "OSC title with BEL dropped",
			in:         "\033]0;window title\aok",
			keepColour: true,
			want:       "ok",
		},
		{
			name:       "charset escape dropped",
			in:         "\033(Btext",
			keepColour: true,
			want:       "text",
		},
		{
			name:       "lone ESC dropped",
			in:         "abc\033",
			keepColour: true,
			want:       "abc",
		},
		{
			name:       "incomplete CSI dropped",
			in:         "abc\033[12",
			keepColour: true,
			want:       "abc",
		},
		{
			name: "tab expanded and bell dropped",
			in:   "a\tb\x07c\x7f",
			want: "a    bc",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeLine(tc.in, tc.keepColour)
			if got != tc.want {
				t.Fatalf("sanitizeLine(%q, %v) = %q, want %q", tc.in, tc.keepColour, got, tc.want)
			}
		})
	}
}

func TestSanitizeTitle(t *testing.T) {
	in := "\033[31mBuild\033[0m\nline2\033]0;x\a\t!"
	got := sanitizeTitle(in)
	want := "Build line2 !"
	if got != want {
		t.Fatalf("sanitizeTitle(%q) = %q, want %q", in, got, want)
	}
}

func TestTruncateEscapes(t *testing.T) {
	if got := truncate("abc\033[12", 10); got != "abc" {
		t.Fatalf("expected incomplete CSI dropped, got %q", got)
	}
	if got := truncate("\033]0;title\ahello", 3); got != "\033]0;title\ahel" {
		t.Fatalf("expected OSC kept whole, got %q", got)
	}
	if got := truncate("ab\033]0;unterminated", 5); got != "ab" {
		t.Fatalf("expected incomplete OSC dropped, got %q", got)
	}
	if got := truncate("ab\033", 5); got != "ab" {
		t.Fatalf("expected trailing lone ESC dropped, got %q", got)
	}
}

func TestRunnerSanitizesOutputAndEscapes(t *testing.T) {
	t.Run("plain mode carriage return", func(t *testing.T) {
		var buf bytes.Buffer
		r := NewRunner([]Entry{{Title: "T", Command: `printf 'a\rb\n'`}}, &buf, true)
		r.plain = true
		if !r.Run() {
			t.Fatal("expected success")
		}
		if len(r.OutputLines) != 1 || !strings.HasSuffix(r.OutputLines[0], "│ b") {
			t.Fatalf("expected 'b' only, got %q", r.OutputLines)
		}
		if strings.Contains(buf.String(), "│ a") {
			t.Fatalf("did not expect 'a' in output: %q", buf.String())
		}
	})

	t.Run("clear screen never reaches writer", func(t *testing.T) {
		var buf bytes.Buffer
		r := NewRunner([]Entry{{Title: "T", Command: `printf '\033[2Jcleared\n'`}}, &buf, true)
		if !r.Run() {
			t.Fatal("expected success")
		}
		if strings.Contains(buf.String(), "\033[2J") {
			t.Fatalf("clear screen sequence reached writer: %q", buf.String())
		}
		if len(r.OutputLines) != 1 || !strings.Contains(r.OutputLines[0], "cleared") {
			t.Fatalf("expected 'cleared' in OutputLines, got %q", r.OutputLines)
		}
	})

	t.Run("title sanitized in NewRunner", func(t *testing.T) {
		var buf bytes.Buffer
		r := NewRunner([]Entry{{Title: "\033[31mBad\nTitle\033[2J", Command: "true"}}, &buf, false)
		if r.Entries[0].Title != "Bad Title" {
			t.Fatalf("expected sanitized title 'Bad Title', got %q", r.Entries[0].Title)
		}
		if _, ok := r.colorMap["Bad Title"]; !ok {
			t.Fatalf("expected colorMap keyed by sanitized title")
		}
	})
}
