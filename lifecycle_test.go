package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// pidCommand returns a command that starts a background sleep in its own
// process group, writes the sleep's PID to dir/name, and waits for it.
// The sleep is a grandchild of choir, so once killed it is reaped by init
// and stops existing (unlike a direct child, which stays a zombie until Wait).
func pidCommand(dir, name string) string {
	f := filepath.Join(dir, name)
	return fmt.Sprintf("sleep 30 & echo $! > %s.tmp && mv %s.tmp %s; wait", f, f, f)
}

// readPids returns the PIDs written by pidCommand into dir.
func readPids(t *testing.T, dir string) []int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "p*"))
	var pids []int
	for _, f := range files {
		if strings.HasSuffix(f, ".tmp") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatalf("bad pid in %s: %q", f, b)
		}
		pids = append(pids, pid)
	}
	return pids
}

// waitDead fails the test if any pid is still alive after timeout.
func waitDead(t *testing.T, pids []int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				syscall.Kill(pid, syscall.SIGKILL) // don't leak it
				t.Fatalf("pid %d survived the stop signal", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// signalOnFirstWrite sends sig to this process on the first write, i.e.
// while Run is still launching commands.
type signalOnFirstWrite struct {
	once sync.Once
	sig  syscall.Signal
}

func (w *signalOnFirstWrite) Write(p []byte) (int, error) {
	w.once.Do(func() { syscall.Kill(os.Getpid(), w.sig) })
	return len(p), nil
}

func TestSignalDuringLaunchKillsEverything(t *testing.T) {
	for _, stream := range []bool{false, true} {
		dir := t.TempDir()
		var entries []Entry
		for i := range 40 {
			name := fmt.Sprintf("p%02d", i)
			entries = append(entries, Entry{Title: name, Command: pidCommand(dir, name)})
		}
		r := NewRunner(entries, &signalOnFirstWrite{sig: syscall.SIGINT}, stream)
		start := time.Now()
		if r.Run() {
			t.Fatal("expected failure after interrupt")
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Fatalf("Run took %v: some command was not killed (stream=%v)", d, stream)
		}
		for i, s := range r.Statuses {
			if s != StatusKilled {
				t.Fatalf("entry %d: expected %s, got %s (stream=%v)", i, StatusKilled, s, stream)
			}
		}
		waitDead(t, readPids(t, dir), 2*time.Second)
	}
}

func TestHangupKillsCommands(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTERM} {
		dir := t.TempDir()
		r := NewRunner([]Entry{{Title: "p0", Command: pidCommand(dir, "p0")}}, io.Discard, false)
		go func() {
			time.Sleep(300 * time.Millisecond)
			syscall.Kill(os.Getpid(), sig)
		}()
		start := time.Now()
		if r.Run() {
			t.Fatalf("expected failure after %v", sig)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("%v did not kill commands (took %v)", sig, d)
		}
		if r.Statuses[0] != StatusKilled {
			t.Fatalf("%v: expected %s, got %s", sig, StatusKilled, r.Statuses[0])
		}
		waitDead(t, readPids(t, dir), 2*time.Second)
	}
}

// signalOnFinalRender sends SIGINT to this process when Run leaves the
// alternate screen, i.e. after the first signal was handled but before Run
// returns.
type signalOnFinalRender struct{}

func (signalOnFinalRender) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("\033[?1049l")) {
		syscall.Kill(os.Getpid(), syscall.SIGINT)
		time.Sleep(50 * time.Millisecond) // let it be delivered before Run returns
	}
	return len(p), nil
}

func TestRepeatSignalIsHarmless(t *testing.T) {
	// If the handler stopped listening after the first SIGINT, the second
	// one would kill the test binary with the default action.
	r := NewRunner(entriesFrom("sleep 10", "sleep 11"), signalOnFinalRender{}, false)
	go func() {
		time.Sleep(300 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	if r.Run() {
		t.Fatal("expected failure after interrupt")
	}
}

// slowWriter records everything and sleeps on writes containing match.
type slowWriter struct {
	match string
	delay time.Duration
	mu    sync.Mutex
	buf   bytes.Buffer
}

func (w *slowWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(w.match)) {
		time.Sleep(w.delay)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

var cursorMoveRe = regexp.MustCompile(`\033\[\d+;1H`)

func TestNoStatusRedrawAfterFinalOutput(t *testing.T) {
	for i := range 5 {
		// Slow status redraws keep the spinner busy (and a tick due) when
		// the commands finish, so it races the final render for the lock.
		w := &slowWriter{match: "\033[K", delay: 100 * time.Millisecond}
		r := NewRunner(entriesFrom("sleep 0.2"), w, false)
		r.Run()
		time.Sleep(300 * time.Millisecond) // a late redraw would land by now
		w.mu.Lock()
		out := w.buf.String()
		w.mu.Unlock()
		// The final output starts where the alternate screen is left.
		idx := strings.LastIndex(out, "\033[?1049l")
		if idx < 0 {
			t.Fatalf("no alternate screen exit in output")
		}
		if tail := out[idx:]; cursorMoveRe.MatchString(tail) {
			t.Fatalf("run %d: status redrawn after final output: %q", i, tail)
		}
	}
}

// blockingWriter blocks every write forever once blocked is set, until
// released. While blocked, the writing goroutine holds the runner's lock.
type blockingWriter struct {
	mu      sync.Mutex
	blocked bool
	release chan struct{}
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	b := w.blocked
	w.mu.Unlock()
	if b {
		<-w.release
	}
	return len(p), nil
}

func TestBlockedWriterDoesNotStopKill(t *testing.T) {
	dir := t.TempDir()
	var entries []Entry
	for i := range 3 {
		name := fmt.Sprintf("p%d", i)
		entries = append(entries, Entry{Title: name, Command: pidCommand(dir, name)})
	}
	w := &blockingWriter{release: make(chan struct{})}
	r := NewRunner(entries, w, false)
	result := make(chan bool)
	go func() { result <- r.Run() }()

	// Wait until every command is running.
	deadline := time.Now().Add(5 * time.Second)
	for len(readPids(t, dir)) < len(entries) {
		if time.Now().After(deadline) {
			t.Fatal("commands did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.mu.Lock()
	w.blocked = true
	w.mu.Unlock()
	time.Sleep(200 * time.Millisecond) // the spinner's next redraw now blocks holding the lock

	syscall.Kill(os.Getpid(), syscall.SIGINT)
	waitDead(t, readPids(t, dir), time.Second)

	close(w.release) // let Run finish
	select {
	case ok := <-result:
		if ok {
			t.Fatal("expected failure after interrupt")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the writer was released")
	}
}
