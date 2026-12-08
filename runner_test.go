package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func entriesFrom(commands ...string) []Entry {
	entries := make([]Entry, len(commands))
	for i, cmd := range commands {
		entries[i] = Entry{Title: cmd, Command: cmd}
	}
	return entries
}

func TestAllCommandsSucceed(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("true", "true", "true"), &buf, false)
	if !r.Run() {
		t.Fatal("expected success when all commands pass")
	}
	for i, s := range r.Statuses {
		if s != StatusDone {
			t.Fatalf("command %d: expected %s, got %s", i, StatusDone, s)
		}
	}
}

func TestOneCommandFails(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("true", "false", "true"), &buf, false)
	if r.Run() {
		t.Fatal("expected failure when a command fails")
	}
	expected := []string{StatusDone, StatusError, StatusDone}
	for i, s := range r.Statuses {
		if s != expected[i] {
			t.Fatalf("command %d: expected %s, got %s", i, expected[i], s)
		}
	}
}

func TestAllCommandsFail(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("false", "false"), &buf, false)
	if r.Run() {
		t.Fatal("expected failure when all commands fail")
	}
	for i, s := range r.Statuses {
		if s != StatusError {
			t.Fatalf("command %d: expected %s, got %s", i, StatusError, s)
		}
	}
}

func TestInitialStatusIsRunning(t *testing.T) {
	r := NewRunner(entriesFrom("true", "false"), io.Discard, false)
	for i, s := range r.Statuses {
		if s != StatusRunning {
			t.Fatalf("command %d: expected initial status %s, got %s", i, StatusRunning, s)
		}
	}
}

func TestRenderCalledOnStatusChange(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("true"), &buf, false)
	r.Run()

	output := buf.String()
	if !strings.Contains(output, StatusDone) {
		t.Fatal("expected output to contain final status")
	}
}

func TestCommandsRunInParallel(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("sleep 0.3", "sleep 0.3", "sleep 0.3"), &buf, false)
	start := time.Now()
	if !r.Run() {
		t.Fatal("expected success")
	}
	if elapsed := time.Since(start); elapsed >= 800*time.Millisecond {
		t.Fatalf("commands did not run in parallel: elapsed %v", elapsed)
	}
}

func TestStatusLayoutCapsRows(t *testing.T) {
	// 100 entries on an 80x40 terminal must fit in the rows we allow.
	if _, rows, _ := statusLayout(100, 80, 38); rows != 38 {
		t.Fatalf("expected rows capped at 38, got %d", rows)
	}
	if _, rows, _ := statusLayout(3, 80, 0); rows != 1 {
		t.Fatalf("expected at least 1 row, got %d", rows)
	}
}

func TestStatusGridShowsHiddenCount(t *testing.T) {
	r := NewRunner(entriesFrom("a", "b", "c", "d", "e"), io.Discard, false)
	lines := r.statusGrid(0, 80, 3) // 1 column at width 80
	if len(lines) != 3 || !strings.Contains(lines[2], "+3 more") {
		t.Fatalf("expected 3 rows ending in '+3 more', got %q", lines)
	}
}

func TestCommandRunsOnce(t *testing.T) {
	// Like running under nohup: children inherit an ignored SIGHUP.
	signal.Ignore(syscall.SIGHUP)
	defer signal.Reset(syscall.SIGHUP)
	f := t.TempDir() + "/count"
	r := NewRunner(entriesFrom("echo x >> "+f), io.Discard, false)
	r.Run()
	data, _ := os.ReadFile(f)
	if n := strings.Count(string(data), "x"); n != 1 {
		t.Fatalf("expected command to run once, ran %d times", n)
	}
}

func TestLongLineDoesNotHang(t *testing.T) {
	for _, stream := range []bool{false, true} {
		done := make(chan bool)
		go func() {
			r := NewRunner(entriesFrom("head -c 2000000 /dev/zero | tr '\\0' a >&2; echo"), io.Discard, stream)
			done <- r.Run()
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("Run hung on a long output line (stream=%v)", stream)
		}
	}
}

// --- Title parsing tests ---

func TestParseEntryWithTitle(t *testing.T) {
	e, err := ParseEntry("Build::make build")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e.Title != "Build" {
		t.Fatalf("expected title 'Build', got %q", e.Title)
	}
	if e.Command != "make build" {
		t.Fatalf("expected command 'make build', got %q", e.Command)
	}
}

func TestParseEntryWithoutTitle(t *testing.T) {
	e, err := ParseEntry("make build")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e.Title != "make build" {
		t.Fatalf("expected title 'make build', got %q", e.Title)
	}
	if e.Command != "make build" {
		t.Fatalf("expected command 'make build', got %q", e.Command)
	}
}

func TestParseEntryTitleTrimmed(t *testing.T) {
	e, err := ParseEntry("  Build  ::  make build  ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e.Title != "Build" {
		t.Fatalf("expected trimmed title 'Build', got %q", e.Title)
	}
	if e.Command != "make build" {
		t.Fatalf("expected trimmed command 'make build', got %q", e.Command)
	}
}

func mustParseEntry(t *testing.T, arg string) Entry {
	t.Helper()
	e, err := ParseEntry(arg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return e
}

func TestCheckUniqueTitles(t *testing.T) {
	if CheckUniqueTitles([]Entry{mustParseEntry(t, "Build::make"), mustParseEntry(t, "Build::go build")}) == nil {
		t.Fatal("expected error for duplicate titles")
	}
	if CheckUniqueTitles([]Entry{mustParseEntry(t, "make build"), mustParseEntry(t, "make build")}) == nil {
		t.Fatal("expected error for duplicate implicit titles")
	}
	if err := CheckUniqueTitles([]Entry{mustParseEntry(t, "Build::make"), mustParseEntry(t, "Test::go test")}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParseEntryOnlyFirstSeparatorSplits(t *testing.T) {
	e, err := ParseEntry("Dump::perl -MData::Dumper -e 1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e.Title != "Dump" || e.Command != "perl -MData::Dumper -e 1" {
		t.Fatalf("unexpected entry: %+v", e)
	}
}

func TestCustomTitleUsedInRunner(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{
		{Title: "Build", Command: "true"},
		{Title: "Test", Command: "true"},
	}
	r := NewRunner(entries, &buf, false)
	r.Run()

	output := buf.String()
	if !strings.Contains(output, "Build") || !strings.Contains(output, "Test") {
		t.Fatal("expected custom titles in output")
	}
}

// --- FormatLabel tests ---

func TestFormatLabelShort(t *testing.T) {
	label := FormatLabel("Build")
	if len(label) != LabelWidth {
		t.Fatalf("expected label length %d, got %d: %q", LabelWidth, len(label), label)
	}
	if label != "Build               " {
		t.Fatalf("unexpected label: %q", label)
	}
}

func TestFormatLabelExact(t *testing.T) {
	title := "12345678901234567890" // exactly 20
	label := FormatLabel(title)
	if label != title {
		t.Fatalf("expected %q, got %q", title, label)
	}
}

func TestFormatLabelLong(t *testing.T) {
	title := "This is a very long title that exceeds twenty"
	label := FormatLabel(title)
	if len(label) != LabelWidth {
		t.Fatalf("expected label length %d, got %d: %q", LabelWidth, len(label), label)
	}
	if label != title[:LabelWidth] {
		t.Fatalf("expected truncated title, got %q", label)
	}
}

func TestTruncateKeepsRunesAndEscapes(t *testing.T) {
	if got := truncate("héllo", 2); got != "hé" {
		t.Fatalf("expected %q, got %q", "hé", got)
	}
	// The colour code is not counted and not cut in half.
	if got := truncate("\033[31mred text", 3); got != "\033[31mred" {
		t.Fatalf("expected colour kept whole, got %q", got)
	}
	if got := FormatLabel("ééé"); utf8.RuneCountInString(got) != LabelWidth {
		t.Fatalf("expected %d runes, got %q", LabelWidth, got)
	}
}

func TestOutputLinesCapped(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner([]Entry{{Title: "T", Command: "seq 1500"}}, &buf, true)
	r.Run()
	if len(r.OutputLines) != MaxKeptLines || !strings.Contains(r.OutputLines[len(r.OutputLines)-1], "1500") {
		t.Fatalf("expected last %d lines kept, got %d", MaxKeptLines, len(r.OutputLines))
	}
}

// --- Template tests ---

func mustExpand(t *testing.T, template string, lines ...string) []Entry {
	t.Helper()
	entries, err := ExpandTemplate(template, lines)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return entries
}

func TestExpandTemplate(t *testing.T) {
	result := mustExpand(t, "echo %%", "foo", "bar", "baz")
	expected := []Entry{{"foo", "echo 'foo'"}, {"bar", "echo 'bar'"}, {"baz", "echo 'baz'"}}
	if len(result) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(result))
	}
	for i, e := range result {
		if e != expected[i] {
			t.Fatalf("entry %d: expected %+v, got %+v", i, expected[i], e)
		}
	}
}

func TestExpandTemplateMultiplePlaceholders(t *testing.T) {
	result := mustExpand(t, "cp %% /tmp/%%", "file.txt")
	if result[0] != (Entry{"file.txt", "cp 'file.txt' /tmp/'file.txt'"}) {
		t.Fatalf("unexpected result: %+v", result[0])
	}
}

func TestExpandTemplateValueWithSeparator(t *testing.T) {
	// IPv6 addresses contain "::" and must not be split into title and command.
	result := mustExpand(t, "ping6 %%", "fe80::1")
	if result[0] != (Entry{"fe80::1", "ping6 'fe80::1'"}) {
		t.Fatalf("unexpected result: %+v", result[0])
	}
}

func TestExpandTemplateRunsCommands(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(mustExpand(t, "echo %%", "hello", "world"), &buf, false)
	if !r.Run() {
		t.Fatal("expected success")
	}
	for i, s := range r.Statuses {
		if s != StatusDone {
			t.Fatalf("command %d: expected %s, got %s", i, StatusDone, s)
		}
	}
}

func TestExpandTemplateQuotesValues(t *testing.T) {
	// Spaces, quotes, shell syntax and %% in the value stay literal.
	value := "it's a;b $(x) 50%%"
	result := mustExpand(t, "printf %s %%", value)
	out, err := exec.Command("sh", "-c", result[0].Command).Output()
	if err != nil || string(out) != value {
		t.Fatalf("expected %q, got %q (err %v)", value, out, err)
	}
}

func TestExpandTemplateTransform(t *testing.T) {
	result := mustExpand(t, "{basename}%%::cat {basename}%%", "/tmp/a b.txt")
	if result[0] != (Entry{"a b.txt", "cat 'a b.txt'"}) {
		t.Fatalf("unexpected result: %+v", result[0])
	}
}

func TestExpandTemplateTransformError(t *testing.T) {
	if _, err := ExpandTemplate("cat {no_such_cmd_xyz}%%", []string{"a"}); err == nil {
		t.Fatal("expected error for failing transform command")
	}
}

func TestExpandTemplateWordBeforePlaceholderIsLiteral(t *testing.T) {
	// "test%%" must not run the test command.
	result := mustExpand(t, "./run test%%", "1")
	if result[0] != (Entry{"1", "./run test'1'"}) {
		t.Fatalf("unexpected result: %+v", result[0])
	}
}

// --- Streaming output tests ---

func TestStreamOutputCaptured(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{{Title: "Echo", Command: "echo hello && echo world"}}
	r := NewRunner(entries, &buf, true)
	r.Run()

	if len(r.OutputLines) != 2 {
		t.Fatalf("expected 2 output lines, got %d", len(r.OutputLines))
	}
	if !strings.Contains(r.OutputLines[0], "hello") {
		t.Fatalf("expected 'hello' in first line, got %q", r.OutputLines[0])
	}
	if !strings.Contains(r.OutputLines[1], "world") {
		t.Fatalf("expected 'world' in second line, got %q", r.OutputLines[1])
	}
}

func TestStreamOutputStderr(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{{Title: "Err", Command: "echo error >&2"}}
	r := NewRunner(entries, &buf, true)
	r.Run()

	if len(r.OutputLines) != 1 {
		t.Fatalf("expected 1 output line, got %d", len(r.OutputLines))
	}
	if !strings.Contains(r.OutputLines[0], "error") {
		t.Fatalf("expected 'error' in output, got %q", r.OutputLines[0])
	}
}

func TestStreamOutputMultipleCommands(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{
		{Title: "A", Command: "echo a"},
		{Title: "B", Command: "echo b"},
	}
	r := NewRunner(entries, &buf, true)
	r.Run()

	output := strings.Join(r.OutputLines, "\n")
	if !strings.Contains(output, "a") || !strings.Contains(output, "b") {
		t.Fatalf("expected output from both commands, got: %s", output)
	}
}

func TestStdoutBlockedByDefault(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{{Title: "Test", Command: "echo hi"}}
	r := NewRunner(entries, &buf, false)
	r.Run()

	for _, line := range r.OutputLines {
		if strings.Contains(line, "hi") {
			t.Fatal("stdout should not be captured when streaming is disabled")
		}
	}
}

func TestStderrShownByDefault(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{{Title: "Test", Command: "echo error >&2"}}
	r := NewRunner(entries, &buf, false)
	r.Run()

	if len(r.OutputLines) != 1 {
		t.Fatalf("expected 1 stderr line, got %d", len(r.OutputLines))
	}
	if !strings.Contains(r.OutputLines[0], "error") {
		t.Fatalf("expected stderr output, got %q", r.OutputLines[0])
	}
}

func TestStdoutShownWithFlag(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{{Title: "Test", Command: "echo hi"}}
	r := NewRunner(entries, &buf, true)
	r.Run()

	if len(r.OutputLines) != 1 {
		t.Fatalf("expected 1 stdout line, got %d", len(r.OutputLines))
	}
	if !strings.Contains(r.OutputLines[0], "hi") {
		t.Fatalf("expected stdout output, got %q", r.OutputLines[0])
	}
}

func TestStreamOutputOrderedByTime(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{
		{Title: "A", Command: "echo A1 && sleep 0.2 && echo A2"},
		{Title: "B", Command: "sleep 0.1 && echo B1"},
	}
	r := NewRunner(entries, &buf, true)
	r.Run()

	if len(r.OutputLines) != 3 {
		t.Fatalf("expected 3 output lines, got %d: %v", len(r.OutputLines), r.OutputLines)
	}
	if !strings.Contains(r.OutputLines[0], "A1") {
		t.Fatalf("expected first line to contain A1, got %q", r.OutputLines[0])
	}
	if !strings.Contains(r.OutputLines[1], "B1") {
		t.Fatalf("expected second line to contain B1, got %q", r.OutputLines[1])
	}
	if !strings.Contains(r.OutputLines[2], "A2") {
		t.Fatalf("expected third line to contain A2, got %q", r.OutputLines[2])
	}
}

// --- Output appears exactly once ---

func TestOutputLineLiveAndReprinted(t *testing.T) {
	var buf bytes.Buffer
	entries := []Entry{{Title: "Test", Command: "echo hello"}}
	r := NewRunner(entries, &buf, true)
	r.Run()

	output := buf.String()
	// The formatted output line should appear exactly once in the raw output
	// (not re-rendered on every spinner tick)
	formatted := FormatOutputLine("Test", "hello", r.outputWidth, 0)
	count := strings.Count(output, formatted)
	if count != 2 {
		// Once during live output, once in final reprint
		t.Fatalf("expected output line to appear exactly twice, appeared %d times", count)
	}
}

func TestPlainOutputHasNoEscapes(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner([]Entry{{Title: "T", Command: "echo hi; sleep 0.2"}}, &buf, true)
	r.plain = true
	r.Run()
	out := buf.String()
	if strings.Contains(out, "\033[K") || strings.Contains(out, "\033[?1049") {
		t.Fatalf("plain output contains terminal control codes: %q", out)
	}
	if strings.Count(out, "hi") != 1 || !strings.Contains(out, StatusDone) {
		t.Fatalf("expected output once and final status, got %q", out)
	}
}

func TestPlainOutputKeepsLongLines(t *testing.T) {
	var buf bytes.Buffer
	long := strings.Repeat("x", 300)
	r := NewRunner([]Entry{{Title: "T", Command: "echo " + long}}, &buf, true)
	r.plain = true
	r.Run()
	if !strings.Contains(buf.String(), long) {
		t.Fatalf("expected full line in plain output, got %q", buf.String())
	}
}

func TestPromptFailsInsteadOfHanging(t *testing.T) {
	// Commands get no controlling terminal, so reading /dev/tty fails fast.
	// Only catches a regression when the tests run from a terminal.
	for _, stream := range []bool{false, true} {
		done := make(chan bool)
		go func() {
			done <- NewRunner(entriesFrom("cat /dev/tty"), io.Discard, stream).Run()
		}()
		select {
		case ok := <-done:
			if ok {
				t.Fatalf("expected failure reading /dev/tty (stream=%v)", stream)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("command reading /dev/tty hung (stream=%v)", stream)
		}
	}
}

func TestInterruptKillsCommands(t *testing.T) {
	for _, stream := range []bool{false, true} {
		r := NewRunner(entriesFrom("sleep 10"), io.Discard, stream)
		go func() {
			time.Sleep(300 * time.Millisecond)
			syscall.Kill(os.Getpid(), syscall.SIGINT)
		}()
		start := time.Now()
		if r.Run() {
			t.Fatal("expected failure after interrupt")
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("interrupt did not kill commands (stream=%v)", stream)
		}
		if r.Statuses[0] != StatusKilled {
			t.Fatalf("expected %s, got %s", StatusKilled, r.Statuses[0])
		}
	}
}

func TestStartFailureShowsReason(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("true"), &buf, false)
	t.Setenv("PATH", "") // sh can't be found, so the command can't start
	if r.Run() {
		t.Fatal("expected failure")
	}
	if len(r.OutputLines) != 1 || !strings.Contains(r.OutputLines[0], "failed to start") {
		t.Fatalf("expected start error in output, got %q", r.OutputLines)
	}
}

func TestBackgroundChildDoesNotBlock(t *testing.T) {
	// The command exits at once; its background child holds the output open.
	for _, plain := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			r := NewRunner(entriesFrom("sleep 5 & echo started"), io.Discard, stream)
			r.plain = plain
			r.waitDelay = 100 * time.Millisecond
			start := time.Now()
			if !r.Run() {
				t.Fatalf("expected success (plain=%v stream=%v)", plain, stream)
			}
			if d := time.Since(start); d > time.Second {
				t.Fatalf("waited %v for background child (plain=%v stream=%v)", d, plain, stream)
			}
		}
	}
}

func TestPlainOutputHasNoColour(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner([]Entry{{Title: "T", Command: "echo hi"}}, &buf, true)
	r.plain = true
	r.Run()
	if strings.Contains(buf.String(), "\033[") {
		t.Fatalf("plain output contains colour codes: %q", buf.String())
	}
}

func TestLineWriterSplitsLines(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("x"), &buf, true)
	w := &lineWriter{r: r, title: "x"}
	w.Write([]byte("one\r\ntw"))
	w.Write([]byte("o\nthree"))
	w.flush()
	want := []string{"one", "two", "three"}
	if len(r.OutputLines) != len(want) {
		t.Fatalf("expected %d lines, got %q", len(want), r.OutputLines)
	}
	for i, line := range r.OutputLines {
		if !strings.HasSuffix(line, "│ "+want[i]+ColorReset) {
			t.Fatalf("line %d: expected %q, got %q", i, want[i], line)
		}
	}
}

func TestInterruptSkipsFinishedCommands(t *testing.T) {
	r := NewRunner(entriesFrom("true", "sleep 10"), io.Discard, false)
	go func() {
		time.Sleep(300 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	r.Run()
	if r.Statuses[0] != StatusDone || r.Statuses[1] != StatusKilled {
		t.Fatalf("expected [done killed], got %q", r.Statuses)
	}
}

func TestStatusOverwritesSameLine(t *testing.T) {
	var buf bytes.Buffer
	r := NewRunner(entriesFrom("true"), &buf, false)
	r.Run()

	output := buf.String()
	// Status is redrawn using absolute positioning + clear line
	overwriteSeq := "\033[K"
	count := strings.Count(output, overwriteSeq)
	if count < 2 {
		t.Fatalf("expected multiple status overwrites, got %d", count)
	}
}
