package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/creack/pty"
	"golang.org/x/term"
)

const (
	StatusRunning = "RUNNING"
	StatusDone    = "✅️"
	StatusError   = "❌"
	StatusKilled  = "☠️"
)

const TitleSeparator = "::"
const LabelWidth = 20

// MaxKeptLines is how many output lines are kept for the final reprint.
const MaxKeptLines = 1000

var SpinnerFrames = []string{"⠋ ", "⠙ ", "⠹ ", "⠸ ", "⠼ ", "⠴ ", "⠦ ", "⠧ ", "⠇ ", "⠏ "}

const StatusCol = 50

// Entry represents a command with an optional custom title.
type Entry struct {
	Title   string
	Command string
}

// placeholderRe matches %% or {cmd}%% (e.g. {basename}%%).
var placeholderRe = regexp.MustCompile(`(?:\{(\w+)\})?%%`)

// shellQuote wraps s in single quotes so sh treats it as one literal word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// expandPlaceholders replaces %% with value and {cmd}%% with the output of
// running cmd with value as its argument. With quote set, inserted text is
// shell-quoted. One pass, so inserted text containing %% is never re-expanded.
func expandPlaceholders(template string, value string, quote bool) (string, error) {
	var cmdErr error
	result := placeholderRe.ReplaceAllStringFunc(template, func(match string) string {
		v := value
		if cmd := placeholderRe.FindStringSubmatch(match)[1]; cmd != "" {
			out, err := exec.Command(cmd, value).Output()
			if err != nil && cmdErr == nil {
				cmdErr = fmt.Errorf("{%s}%%%%: %v", cmd, err)
			}
			v = strings.TrimRight(string(out), "\n")
		}
		if quote {
			return shellQuote(v)
		}
		return v
	})
	return result, cmdErr
}

// ExpandTemplate generates entries from a template and input lines. The
// value is never parsed for "::", so values like IPv6 addresses stay whole.
func ExpandTemplate(template string, lines []string) ([]Entry, error) {
	titleTemplate, cmdTemplate, hasTitle := strings.Cut(template, TitleSeparator)
	if !hasTitle {
		cmdTemplate = template
	}
	var result []Entry
	for _, line := range lines {
		title := strings.TrimSpace(line)
		if hasTitle {
			t, err := expandPlaceholders(titleTemplate, line, false)
			if err != nil {
				return nil, fmt.Errorf("input line %q: %w", line, err)
			}
			title = strings.TrimSpace(t)
		}
		if title == "" {
			return nil, fmt.Errorf("input line %q expands to an empty title", line)
		}
		cmd, err := expandPlaceholders(cmdTemplate, line, true)
		if err != nil {
			return nil, fmt.Errorf("input line %q: %w", line, err)
		}
		cmd = strings.TrimSpace(cmd)
		if cmd == "" {
			return nil, fmt.Errorf("input line %q expands to an empty command", line)
		}
		result = append(result, Entry{Title: title, Command: cmd})
	}
	return result, nil
}

// ParseEntry parses a command argument, extracting an optional title.
// Only the first "::" splits, so "T::perl -MData::Dumper" keeps its command.
func ParseEntry(arg string) (Entry, error) {
	if title, cmd, ok := strings.Cut(arg, TitleSeparator); ok {
		title = strings.TrimSpace(title)
		cmd = strings.TrimSpace(cmd)
		if title == "" {
			return Entry{}, fmt.Errorf("entry %q has an empty title", arg)
		}
		if cmd == "" {
			return Entry{}, fmt.Errorf("entry %q has an empty command", arg)
		}
		return Entry{Title: title, Command: cmd}, nil
	}
	command := strings.TrimSpace(arg)
	if command == "" {
		return Entry{}, fmt.Errorf("entry %q has an empty command", arg)
	}
	return Entry{Title: command, Command: command}, nil
}

// CheckUniqueTitles returns an error if two entries share a title.
func CheckUniqueTitles(entries []Entry) error {
	seen := make(map[string]bool)
	for _, e := range entries {
		if seen[e.Title] {
			return fmt.Errorf("duplicate title: %q", e.Title)
		}
		seen[e.Title] = true
	}
	return nil
}

// truncate keeps the first n visible runes of s. ANSI escape sequences
// (colours, OSC, etc.) are kept whole and not counted; incomplete escapes at
// the end are omitted.
// shortcut: counts runes, not terminal cells, so wide chars (CJK, emoji) overflow; use a width library if that matters.
func truncate(s string, n int) string {
	visible := 0
	for i := 0; i < len(s); {
		if s[i] == '\033' {
			l, _, complete := escapeLen(s, i)
			if !complete {
				return s[:i]
			}
			i += l
			continue
		}
		if visible == n {
			return s[:i]
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		visible++
	}
	return s
}

// FormatLabel pads/truncates a title to LabelWidth.
func FormatLabel(title string) string {
	title = truncate(title, LabelWidth)
	return title + strings.Repeat(" ", LabelWidth-utf8.RuneCountInString(title))
}

// outputTextWidth is how many columns of command output fit on a line of
// maxWidth after the label and " │ " (see FormatOutputLine). It is also the
// column count a command's pty reports.
func outputTextWidth(maxWidth int) int {
	return max(maxWidth-LabelWidth-3, 10)
}

// termSize returns the size of w if it is a terminal, else 80x24.
func termSize(w io.Writer) (width, height int) {
	if f, ok := w.(*os.File); ok {
		if tw, th, err := term.GetSize(int(f.Fd())); err == nil && tw > 0 && th > 0 {
			return tw, th
		}
	}
	return 80, 24
}

// statusLayout returns the status grid shape for n entries in termWidth,
// using at most maxRows rows (at least 1).
func statusLayout(n, termWidth, maxRows int) (cols, rows, colWidth int) {
	innerWidth := termWidth - 2
	// Each column is StatusCol+4 wide (title, padding, icon), plus 3 for " │ " between columns.
	cols = max((innerWidth+3)/(StatusCol+4+3), 1)
	rows = (n + cols - 1) / cols
	if rows > maxRows {
		rows = max(maxRows, 1)
	}
	colWidth = (innerWidth - (cols-1)*3) / cols
	return cols, rows, colWidth
}

// LabelColors is the set of ANSI colors used for output labels.
var LabelColors = []string{
	"\033[36m", // cyan
	"\033[33m", // yellow
	"\033[35m", // magenta
	"\033[32m", // green
	"\033[34m", // blue
	"\033[31m", // red
	"\033[96m", // bright cyan
	"\033[93m", // bright yellow
	"\033[95m", // bright magenta
	"\033[92m", // bright green
}

const ColorReset = "\033[0m"

// FormatOutputLine formats a line of command output with a coloured label.
func FormatOutputLine(title string, line string, maxWidth int, colorIdx int) string {
	label := FormatLabel(title)
	color := LabelColors[colorIdx%len(LabelColors)]
	coloredLabel := color + label + ColorReset + " │ "
	maxLine := outputTextWidth(maxWidth)
	// Reset so a colour cut off mid-line doesn't leak into later output.
	return coloredLabel + truncate(line, maxLine) + ColorReset
}

// Runner executes commands in parallel and tracks their statuses.
type Runner struct {
	Entries  []Entry
	Statuses []string

	StreamOut    bool
	OutputLines  []string
	termWidth    int
	outputWidth  int
	statusHeight int // rows for status entries + 1 for divider
	scrollEnd    int // last row of the output area
	colorMap     map[string]int
	mu           sync.Mutex
	writer       io.Writer
	termHeight   int
	plain        bool       // writer is not a terminal: no live redraw, output printed as it comes
	ptys         []*os.File // per entry: open pty master, for resizing; guarded by mu
	waitDelay    time.Duration

	// Lock order: procMu and mu are never held at the same time. procMu is
	// only held for short, non-blocking work (no writes), so a signal can
	// always kill commands even while mu is held by a write to a slow or
	// blocked writer.
	procMu   sync.Mutex
	procs    []*os.Process // per entry, for cleanup; guarded by procMu
	finished []bool        // per entry: reaped or never started; guarded by procMu
	stopping bool          // a stop signal arrived; guarded by procMu
}

// NewRunner creates a Runner for the given entries.
func NewRunner(entries []Entry, writer io.Writer, streamOutput bool) *Runner {
	sanitized := make([]Entry, len(entries))
	statuses := make([]string, len(entries))
	colorMap := make(map[string]int)
	for i, e := range entries {
		e.Title = sanitizeTitle(e.Title)
		sanitized[i] = e
		statuses[i] = StatusRunning
		colorMap[e.Title] = i
	}
	entries = sanitized
	r := &Runner{
		Entries:   entries,
		Statuses:  statuses,
		procs:     make([]*os.Process, len(entries)),
		ptys:      make([]*os.File, len(entries)),
		StreamOut: streamOutput,
		colorMap:  colorMap,
		writer:    writer,
		waitDelay: time.Second,
	}
	r.computeLayout(termSize(writer))
	return r
}

// computeLayout sets the screen layout for a w x h terminal. Caller holds
// mu (or is the only user of r).
func (r *Runner) computeLayout(w, h int) {
	w, h = max(w, 2), max(h, 1) // strings.Repeat("─", w-2) must not panic
	// Leave at least one output line and the divider.
	_, statusRows, _ := statusLayout(len(r.Entries), w, h-2)
	r.termWidth = w
	r.termHeight = h
	r.outputWidth = w - 2
	r.statusHeight = statusRows + 1 // entries + divider
	r.scrollEnd = max(h-r.statusHeight, 1)
}

// ptySize is the size a command's pty reports: the output area of the
// screen. Caller holds mu.
func (r *Runner) ptySize() (rows, cols int) {
	return r.scrollEnd, outputTextWidth(r.outputWidth)
}

// setPtySize sets the window size of a pty. Unlike pty.Setsize it doesn't
// call f.Fd(), which would switch a non-blocking master back to blocking
// mode and break its read deadlines.
func setPtySize(f *os.File, rows, cols int) error {
	ws := struct{ row, col, x, y uint16 }{uint16(rows), uint16(cols), 0, 0}
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	err = rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	})
	if err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// resize adapts the screen to a new w x h terminal: new layout and scroll
// region, output area and status redrawn, ptys resized, and commands with a
// pty sent SIGWINCH (they have no controlling terminal, so the kernel won't).
func (r *Runner) resize(w, h int) {
	if r.plain {
		return
	}
	r.mu.Lock()
	r.computeLayout(w, h)
	var buf strings.Builder
	// New scroll region, then clear: the old status area may now be inside
	// the output area, and the terminal may have reflowed the screen.
	fmt.Fprintf(&buf, "\033[1;%dr\033[2J", r.scrollEnd)
	// Refill the output area with the latest lines, cut to the new width.
	lines := r.OutputLines[max(len(r.OutputLines)-r.scrollEnd, 0):]
	first := r.scrollEnd - len(lines) + 1
	for i, line := range lines {
		fmt.Fprintf(&buf, "\033[%d;1H %s%s", first+i, truncate(line, r.outputWidth), ColorReset)
	}
	fmt.Fprint(r.writer, buf.String())
	r.renderStatus(0)
	rows, cols := r.ptySize()
	var withPty []int
	for i, p := range r.ptys {
		if p != nil {
			_ = setPtySize(p, rows, cols)
			withPty = append(withPty, i)
		}
	}
	r.mu.Unlock()

	// Separately from mu (lock order): never signal a reaped command.
	r.procMu.Lock()
	for _, i := range withPty {
		if p := r.procs[i]; p != nil && i < len(r.finished) && !r.finished[i] {
			_ = syscall.Kill(-p.Pid, syscall.SIGWINCH)
		}
	}
	r.procMu.Unlock()
}

// watchResize applies terminal resizes (SIGWINCH) until done is closed.
func (r *Runner) watchResize(done <-chan struct{}) {
	if r.plain {
		return
	}
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	for {
		select {
		case <-winch:
			r.resize(termSize(r.writer))
		case <-done:
			return
		}
	}
}

// setupScrollRegion sets up the alternate screen and scroll region.
func (r *Runner) setupScrollRegion() {
	if r.plain {
		return
	}
	// Switch to alternate screen buffer (preserves main scrollback)
	fmt.Fprintf(r.writer, "\033[?1049h")
	fmt.Fprintf(r.writer, "\033[?25l") // Hide cursor
	// Set scroll region to top portion
	fmt.Fprintf(r.writer, "\033[1;%dr", r.scrollEnd)
	// Position cursor at bottom of scroll region
	fmt.Fprintf(r.writer, "\033[%d;1H", r.scrollEnd)
}

// resetScrollRegion restores the terminal to normal state.
func (r *Runner) resetScrollRegion() {
	if r.plain {
		return
	}
	// Reset scroll region
	fmt.Fprintf(r.writer, "\033[r")
	// Show cursor
	fmt.Fprintf(r.writer, "\033[?25h")
	// Switch back to main screen buffer
	fmt.Fprintf(r.writer, "\033[?1049l")
}

// printFinalOutput reprints the captured output and final status to the main buffer.
func (r *Runner) printFinalOutput() {
	termWidth := r.termWidth
	// Single blank line between command and output
	fmt.Fprintf(r.writer, "\n")
	// Reprint all captured output lines (plain mode already printed them)
	if !r.plain {
		for _, line := range r.OutputLines {
			fmt.Fprintf(r.writer, "%s\n", line)
		}
	}
	// Print divider
	fmt.Fprintf(r.writer, " %s\n", strings.Repeat("─", termWidth-2))
	// Print final status (main buffer scrolls, so no row limit)
	for _, line := range r.statusGrid(0, termWidth, len(r.Entries)) {
		fmt.Fprintf(r.writer, " %s\n", line)
	}
}

// statusGrid lays out entry titles and statuses in column-major rows of at
// most maxRows. If entries don't fit, the last cell shows how many are hidden.
func (r *Runner) statusGrid(frame, termWidth, maxRows int) []string {
	n := len(r.Entries)
	cols, rows, colWidth := statusLayout(n, termWidth, maxRows)
	lastSlot := cols*rows - 1
	statusDisplayWidth := 2
	lines := make([]string, rows)
	for row := 0; row < rows; row++ {
		var b strings.Builder
		for col := 0; col < cols; col++ {
			idx := col*rows + row
			if idx >= n {
				continue
			}
			if col > 0 {
				b.WriteString(" │ ")
			}
			// shortcut: hidden entries are simply the last ones, not the running/failed ones; prioritise if users ask.
			if idx == lastSlot && n > lastSlot+1 {
				b.WriteString(fmt.Sprintf("… +%d more", n-lastSlot))
				continue
			}
			status := r.Statuses[idx]
			if status == StatusRunning {
				status = SpinnerFrames[frame%len(SpinnerFrames)]
			}
			title := r.Entries[idx].Title
			maxTitle := max(colWidth-statusDisplayWidth-1, 5)
			title = truncate(title, maxTitle)
			padding := max(colWidth-utf8.RuneCountInString(title)-statusDisplayWidth, 1)
			b.WriteString(fmt.Sprintf("%s%*s%s", title, padding, "", status))
		}
		lines[row] = b.String()
	}
	return lines
}

// renderStatus redraws the fixed status area (divider + entries) at the bottom.
func (r *Runner) renderStatus(frame int) {
	if r.plain {
		return
	}
	var buf strings.Builder
	startRow := r.termHeight - r.statusHeight + 1
	termWidth := r.termWidth
	// Draw divider
	buf.WriteString(fmt.Sprintf("\033[%d;1H\033[K %s", startRow, strings.Repeat("─", termWidth-2)))
	// Never draw more rows than were reserved, even if the terminal was resized.
	for row, line := range r.statusGrid(frame, termWidth, r.statusHeight-1) {
		buf.WriteString(fmt.Sprintf("\033[%d;1H\033[K %s", startRow+1+row, line))
	}
	// Move cursor back to the scroll region
	buf.WriteString(fmt.Sprintf("\033[%d;1H", r.scrollEnd))
	fmt.Fprint(r.writer, buf.String())
}

// emitOutput prints a new output line in the scroll region.
func (r *Runner) emitOutput(title string, line string) {
	var formatted string
	if r.plain {
		// No screen to fit and maybe no colour support: whole line, no colour codes.
		formatted = FormatLabel(title) + " │ " + line
	} else {
		formatted = FormatOutputLine(title, line, r.outputWidth, r.colorMap[title])
	}
	r.OutputLines = append(r.OutputLines, formatted)
	if len(r.OutputLines) > MaxKeptLines {
		r.OutputLines = r.OutputLines[1:]
	}
	if r.plain {
		fmt.Fprintf(r.writer, " %s\n", formatted)
		return
	}
	// Position at bottom of scroll region and print with newline to scroll
	fmt.Fprintf(r.writer, "\033[%d;1H\n\033[K %s", r.scrollEnd, formatted)
}

// stopSignals are the signals that stop all commands. Commands run in their
// own session, so a terminal hang-up never reaches them: choir must pass it on.
var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// stop kills every command still running and stops new launches. Safe to
// call repeatedly: a repeat signal just re-kills what is still running.
func (r *Runner) stop() {
	r.procMu.Lock()
	r.stopping = true
	var victims []int
	// Kill only commands not yet reaped: a reaped command's PID may already
	// belong to an unrelated process.
	for i, done := range r.finished {
		if done {
			continue
		}
		victims = append(victims, i)
		if p := r.procs[i]; p != nil {
			_ = syscall.Kill(-p.Pid, syscall.SIGKILL) // whole process group
		}
		// Not started yet (or not stored yet): its goroutine sees stopping
		// and kills or skips it.
	}
	r.procMu.Unlock()

	// Statuses are display state, under mu; this may wait for a slow writer,
	// but the kill above has already happened.
	r.mu.Lock()
	for _, i := range victims {
		if r.Statuses[i] == StatusRunning {
			r.Statuses[i] = StatusKilled
		}
	}
	r.renderStatus(0)
	r.mu.Unlock()
}

// Run executes all commands in parallel. Returns true if all succeeded.
func (r *Runner) Run() bool {
	var wg sync.WaitGroup

	r.procMu.Lock()
	r.finished = make([]bool, len(r.Entries))
	r.stopping = false
	r.procMu.Unlock()

	// Keep stop signals captured until Run returns, so a repeat Ctrl-C can't
	// kill choir with the default action and orphan commands.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, stopSignals...)
	defer signal.Stop(sigCh)

	r.mu.Lock()
	r.setupScrollRegion()
	r.renderStatus(0)
	r.mu.Unlock()

	// Background goroutines (spinner, signal handler); joined before the
	// final render so nothing redraws over the main screen.
	var bg sync.WaitGroup
	done := make(chan struct{})

	// Spinner ticker
	bg.Add(1)
	go func() {
		defer bg.Done()
		if r.plain {
			return // nothing to animate
		}
		frame := 0
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				frame++
				r.mu.Lock()
				r.renderStatus(frame)
				r.mu.Unlock()
			}
		}
	}()

	// Signal handler goroutine: handles every signal until Run finishes.
	bg.Add(1)
	go func() {
		defer bg.Done()
		for {
			select {
			case <-sigCh:
				r.stop()
			case <-done:
				return
			}
		}
	}()

	// Terminal resize handler (no-op in plain mode).
	bg.Add(1)
	go func() {
		defer bg.Done()
		r.watchResize(done)
	}()

	for i, entry := range r.Entries {
		wg.Add(1)
		go func(idx int, e Entry) {
			defer wg.Done()

			// Don't launch anything once a stop signal has arrived.
			r.procMu.Lock()
			stopping := r.stopping
			if stopping {
				r.finished[idx] = true
			}
			r.procMu.Unlock()
			if stopping {
				r.mu.Lock()
				r.Statuses[idx] = StatusKilled
				r.renderStatus(0)
				r.mu.Unlock()
				return
			}

			c := exec.Command("sh", "-c", e.Command)
			// New session: its own process group so Ctrl-C reaches children, and
			// no controlling terminal, so prompts (ssh, sudo) fail instead of hanging.
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			// A background child (e.g. "server &") may keep the output open after
			// the command exits; stop waiting for it after this long.
			c.WaitDelay = r.waitDelay
			lw := &lineWriter{r: r, title: e.Title}
			var ptmx *os.File
			var err error
			switch {
			case r.StreamOut && !r.plain:
				// pty on stdout+stderr so commands emit colour as if on a terminal
				var tty *os.File
				var perr error
				if ptmx, tty, perr = openPty(); perr != nil {
					// No pty (e.g. out of ptys): still run the command, on pipes.
					r.mu.Lock()
					r.emitOutput(e.Title, "no pty, using pipes: "+perr.Error())
					r.mu.Unlock()
					ptmx = nil
					c.Stdout, c.Stderr = lw, lw
					err = c.Start()
					break
				}
				r.mu.Lock()
				rows, cols := r.ptySize()
				_ = setPtySize(ptmx, rows, cols)
				r.ptys[idx] = ptmx // resize keeps it sized from now on
				r.mu.Unlock()
				c.Stdout, c.Stderr = tty, tty
				err = c.Start()
				tty.Close() // only the child holds it now, so reads end when it exits
			case r.StreamOut:
				c.Stdout, c.Stderr = lw, lw // same writer: exec serialises the writes
				err = c.Start()
			default:
				c.Stderr = lw
				err = c.Start()
			}
			if err != nil {
				if ptmx != nil {
					r.closePty(idx, ptmx)
				}
				r.procMu.Lock()
				r.finished[idx] = true
				r.procMu.Unlock()
				r.mu.Lock()
				r.emitOutput(e.Title, "failed to start: "+err.Error())
				r.setStatus(idx, StatusError)
				r.renderStatus(0)
				r.mu.Unlock()
				return
			}
			r.procMu.Lock()
			r.procs[idx] = c.Process
			if r.stopping {
				// The signal came while this command was starting, so the
				// handler couldn't kill it: do it now.
				_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
			}
			r.procMu.Unlock()

			var copied chan struct{}
			if ptmx != nil {
				copied = make(chan struct{})
				go func() {
					_, _ = io.Copy(lw, ptmx)
					close(copied)
				}()
			}
			err = c.Wait()
			// Reaped: from now on its PID may be reused, so never signal it again.
			r.procMu.Lock()
			r.finished[idx] = true
			r.procs[idx] = nil
			stopped := r.stopping
			r.procMu.Unlock()
			if ptmx != nil {
				// WaitDelay only covers pipes exec made itself, so do the same for the pty.
				select {
				case <-copied:
				case <-time.After(c.WaitDelay):
					ptmx.SetReadDeadline(time.Now())
				}
				<-copied
				r.closePty(idx, ptmx)
			}
			lw.flush()
			if errors.Is(err, exec.ErrWaitDelay) {
				err = nil // the command itself succeeded
			}
			r.mu.Lock()
			switch {
			case stopped && err != nil:
				r.Statuses[idx] = StatusKilled
			case err != nil:
				r.setStatus(idx, StatusError)
			default:
				r.setStatus(idx, StatusDone)
			}
			r.renderStatus(0)
			r.mu.Unlock()
		}(i, entry)
	}

	wg.Wait()
	close(done)
	bg.Wait() // no spinner or signal-handler redraw after this point

	// Final render - switch back to main buffer and reprint output
	r.mu.Lock()
	r.resetScrollRegion()
	r.printFinalOutput()
	r.mu.Unlock()

	for _, s := range r.Statuses {
		if s == StatusError || s == StatusKilled {
			return false
		}
	}
	return true
}

// closePty stops resizing entry idx's pty, then closes it.
func (r *Runner) closePty(idx int, ptmx *os.File) {
	r.mu.Lock()
	r.ptys[idx] = nil
	r.mu.Unlock()
	ptmx.Close()
}

// openPty opens a pty; a variable so tests can make it fail.
var openPty = openPtyPair

// openPtyPair opens a pty whose master side supports read deadlines, so a
// background child holding the pty open can't block us forever.
func openPtyPair() (ptmx, tty *os.File, err error) {
	p, tty, err := pty.Open()
	if err != nil {
		return nil, nil, err
	}
	defer p.Close()
	// A non-blocking fd goes through Go's poller, which is what makes deadlines work.
	fd, err := syscall.Dup(int(p.Fd()))
	if err != nil {
		tty.Close()
		return nil, nil, err
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		syscall.Close(fd)
		tty.Close()
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd), p.Name()), tty, nil
}

// lineWriter splits written output into lines and emits each one.
type lineWriter struct {
	r     *Runner
	title string
	buf   []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.emit(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > 1<<20 {
		w.flush() // no newline in 1 MB: emit it anyway so memory stays bounded
	}
	return len(p), nil
}

// flush emits any trailing text that had no newline.
func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.emit(w.buf)
		w.buf = nil
	}
}

func (w *lineWriter) emit(line []byte) {
	w.r.mu.Lock()
	clean := sanitizeLine(string(line), !w.r.plain)
	w.r.emitOutput(w.title, clean)
	w.r.mu.Unlock()
}

// setStatus sets the status for an entry, but won't overwrite StatusKilled.
func (r *Runner) setStatus(idx int, status string) {
	if r.Statuses[idx] != StatusKilled {
		r.Statuses[idx] = status
	}
}
