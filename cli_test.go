package main

import (
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    options
		wantErr string
	}{
		{name: "output", args: []string{"-o", "echo hi"}, want: options{streamOutput: true, commands: []string{"echo hi"}}},
		{name: "long output", args: []string{"--output", "echo hi"}, want: options{streamOutput: true, commands: []string{"echo hi"}}},
		{name: "template", args: []string{"-t", "echo %%", "one"}, want: options{template: "echo %%", commands: []string{"one"}}},
		{name: "long template", args: []string{"--template", "echo %%", "one"}, want: options{template: "echo %%", commands: []string{"one"}}},
		{name: "template equals", args: []string{"--template=echo %%", "one"}, want: options{template: "echo %%", commands: []string{"one"}}},
		{name: "short template equals", args: []string{"-t=echo %%", "one"}, want: options{template: "echo %%", commands: []string{"one"}}},
		{name: "short template attached", args: []string{"-tox", "one"}, want: options{template: "ox", commands: []string{"one"}}},
		{name: "help", args: []string{"echo hi", "-h"}, want: options{help: true, commands: []string{"echo hi"}}},
		{name: "long help", args: []string{"--help", "echo hi"}, want: options{help: true, commands: []string{"echo hi"}}},
		{name: "double dash", args: []string{"--", "-echo-like-cmd", "--output"}, want: options{commands: []string{"-echo-like-cmd", "--output"}}},
		{name: "bare dash", args: []string{"-"}, want: options{commands: []string{"-"}}},
		{name: "combined oh", args: []string{"-oh", "echo hi"}, want: options{streamOutput: true, help: true, commands: []string{"echo hi"}}},
		{name: "combined ot", args: []string{"-ot", "echo %%", "one"}, want: options{streamOutput: true, template: "echo %%", commands: []string{"one"}}},
		{name: "template twice last wins", args: []string{"-t", "first", "--template=second", "one"}, want: options{template: "second", commands: []string{"one"}}},
		{name: "missing template", args: []string{"-t"}, wantErr: "requires a value"},
		{name: "empty template equals", args: []string{"--template="}, wantErr: "requires a value"},
		{name: "unknown", args: []string{"--wat"}, wantErr: "unknown flag"},
		{name: "unknown short cluster", args: []string{"-ox"}, wantErr: "unknown flag"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseArgs(tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.streamOutput != tt.want.streamOutput || got.template != tt.want.template || got.help != tt.want.help {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			if strings.Join(got.commands, "\x00") != strings.Join(tt.want.commands, "\x00") {
				t.Fatalf("commands got %q, want %q", got.commands, tt.want.commands)
			}
		})
	}
}

func TestParseEntryErrors(t *testing.T) {
	for _, arg := range []string{"::echo hi", "T::", "T::   ", "   "} {
		if _, err := ParseEntry(arg); err == nil {
			t.Errorf("ParseEntry(%q) expected error", arg)
		}
	}
}

func TestExpandTemplateEmptyValues(t *testing.T) {
	for _, tt := range []struct {
		name     string
		template string
		line     string
	}{
		{name: "empty title", template: "::%%", line: "a"},
		{name: "empty command", template: "%%::", line: "a"},
		{name: "whitespace title", template: "%%::echo %%", line: "   "},
		{name: "whitespace command", template: "%%", line: "   "},
	} {
		_, err := ExpandTemplate(tt.template, []string{tt.line})
		if err == nil {
			t.Errorf("%s: expected error", tt.name)
		} else if !strings.Contains(err.Error(), tt.line) {
			t.Errorf("%s: error %q should name input line %q", tt.name, err, tt.line)
		}
	}
}

func TestReadStdinLinesLongLine(t *testing.T) {
	line := strings.Repeat("x", 200*1024)
	got, err := readStdinLines(strings.NewReader(line + "\nsecond\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got[0] != line || got[1] != "second" {
		t.Fatalf("unexpected lines: first length=%d, count=%d", len(got[0]), len(got))
	}
}

func TestReadStdinLinesNoTrailingNewline(t *testing.T) {
	got, err := readStdinLines(strings.NewReader("a\nb"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("got %v", got)
	}
}
