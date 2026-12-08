package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// safeBuffer is a bytes.Buffer usable from several goroutines.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func outputContains(r *Runner, s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.OutputLines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

func TestComputeLayout(t *testing.T) {
	r := NewRunner(entriesFrom("a", "b", "c"), io.Discard, true)
	// Not a terminal: 80x24 fallback.
	if r.termWidth != 80 || r.termHeight != 24 {
		t.Fatalf("fallback size = %dx%d, want 80x24", r.termWidth, r.termHeight)
	}
	r.computeLayout(120, 40)
	_, statusRows, _ := statusLayout(3, 120, 38)
	if r.termWidth != 120 || r.termHeight != 40 || r.outputWidth != 118 ||
		r.statusHeight != statusRows+1 || r.scrollEnd != 40-(statusRows+1) {
		t.Fatalf("bad layout: %+v", r)
	}
	rows, cols := r.ptySize()
	if rows != r.scrollEnd || cols != 118-LabelWidth-3 {
		t.Fatalf("ptySize = %d,%d", rows, cols)
	}
	// Tiny terminals don't panic and keep a usable layout.
	r.computeLayout(1, 1)
	if r.scrollEnd < 1 || r.termWidth < 2 {
		t.Fatalf("tiny layout: %+v", r)
	}
	r.renderStatus(0)
}

func TestOutputTextWidthMatchesFormatOutputLine(t *testing.T) {
	for _, w := range []int{20, 40, 78, 118} {
		line := FormatOutputLine("T", strings.Repeat("x", 500), w, 0)
		got := strings.Count(line, "x")
		if got != outputTextWidth(w) {
			t.Fatalf("width %d: %d chars of output, outputTextWidth=%d", w, got, outputTextWidth(w))
		}
	}
	if outputTextWidth(5) != 10 {
		t.Fatalf("minimum width not applied")
	}
}

func TestSetPtySizeKeepsNonblocking(t *testing.T) {
	ptmx, tty, err := openPty()
	if err != nil {
		t.Skip("no pty:", err)
	}
	defer ptmx.Close()
	defer tty.Close()
	if err := setPtySize(ptmx, 33, 77); err != nil {
		t.Fatal(err)
	}
	ws, err := pty.GetsizeFull(tty)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Rows != 33 || ws.Cols != 77 {
		t.Fatalf("size = %dx%d, want 33 rows 77 cols", ws.Rows, ws.Cols)
	}
	// Read deadlines still work, i.e. the master was not made blocking.
	ptmx.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	done := make(chan error, 1)
	go func() {
		_, err := ptmx.Read(make([]byte, 10))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read err = %v, want deadline exceeded", err)
		}
	case <-time.After(2 * time.Second):
		ptmx.Close()
		t.Fatal("read deadline ignored after setPtySize")
	}
}

func TestPtyIsSized(t *testing.T) {
	r := NewRunner([]Entry{{Title: "T", Command: "stty size <&1"}}, io.Discard, true)
	rows, cols := r.ptySize()
	if !r.Run() {
		t.Fatalf("command failed: %q", r.OutputLines)
	}
	want := fmt.Sprintf("%d %d", rows, cols)
	if !outputContains(r, want) {
		t.Fatalf("stty size: want %q in %q", want, r.OutputLines)
	}
}

func TestPtyOpenFailureFallsBackToPipes(t *testing.T) {
	old := openPty
	openPty = func() (*os.File, *os.File, error) { return nil, nil, errors.New("out of ptys") }
	defer func() { openPty = old }()

	r := NewRunner([]Entry{{Title: "T", Command: "echo hello; echo oops >&2"}}, io.Discard, true)
	if !r.Run() {
		t.Fatalf("command failed: %q", r.OutputLines)
	}
	for _, s := range []string{"hello", "oops", "out of ptys"} {
		if !outputContains(r, s) {
			t.Fatalf("missing %q in %q", s, r.OutputLines)
		}
	}
}

func TestResizeRedrawsAndUpdatesLayout(t *testing.T) {
	var buf safeBuffer
	r := NewRunner(entriesFrom("a", "b"), &buf, true)
	r.OutputLines = []string{"line1", "line2"}
	r.resize(120, 40)
	if r.termWidth != 120 || r.termHeight != 40 || r.outputWidth != 118 {
		t.Fatalf("layout not updated: %+v", r)
	}
	out := buf.String()
	if !strings.Contains(out, fmt.Sprintf("\033[1;%dr", r.scrollEnd)) {
		t.Fatalf("no scroll region for row %d in %q", r.scrollEnd, out)
	}
	if !strings.Contains(out, "\033[2J") || !strings.Contains(out, "line2") {
		t.Fatalf("screen not redrawn: %q", out)
	}
	// Status divider spans the new width.
	if !strings.Contains(out, strings.Repeat("─", 118)) {
		t.Fatalf("status not redrawn at new width: %q", out)
	}

	// Plain mode: no-op.
	var pbuf safeBuffer
	p := NewRunner(entriesFrom("a"), &pbuf, true)
	p.plain = true
	p.resize(120, 40)
	if pbuf.String() != "" || p.termWidth != 80 {
		t.Fatalf("plain resize did something: %q", pbuf.String())
	}
}

func TestResizeReachesRunningCommand(t *testing.T) {
	// Prints its size and whether it got SIGWINCH, until it has seen one.
	cmd := `trap 'echo got-winch; stty size <&1; exit 0' WINCH; i=0; while [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done; exit 1`
	var buf safeBuffer
	r := NewRunner([]Entry{{Title: "T", Command: cmd}}, &buf, true)
	result := make(chan bool, 1)
	go func() { result <- r.Run() }()

	// Wait until the command has its pty and the trap is installed.
	deadline := time.Now().Add(3 * time.Second)
	for {
		r.mu.Lock()
		ready := r.ptys[0] != nil
		r.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pty never opened")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	r.resize(120, 40)
	r.mu.Lock()
	rows, cols := r.ptySize()
	r.mu.Unlock()

	select {
	case ok := <-result:
		if !ok {
			t.Fatalf("command got no SIGWINCH: %q", r.OutputLines)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not finish")
	}
	want := fmt.Sprintf("%d %d", rows, cols)
	if !outputContains(r, "got-winch") || !outputContains(r, want) {
		t.Fatalf("want got-winch and %q in %q", want, r.OutputLines)
	}
}
