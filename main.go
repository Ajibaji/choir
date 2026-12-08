package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"golang.org/x/term"
)

func main() {
	args := os.Args[1:]

	// Parse flags
	streamOutput := false
	template := ""
	var commands []string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--output", "-o":
			streamOutput = true
		case "--template", "-t":
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "Error: --template requires a value\n")
				os.Exit(1)
			}
			i++
			template = args[i]
		case "--help", "-h":
			usage(os.Stdout)
			os.Exit(0)
		default:
			if strings.HasPrefix(args[i], "-") {
				fmt.Fprintf(os.Stderr, "Error: unknown flag %q\n", args[i])
				usage(os.Stderr)
				os.Exit(1)
			}
			commands = append(commands, args[i])
		}
	}

	entries := make([]Entry, 0, len(commands))
	for _, c := range commands {
		entries = append(entries, ParseEntry(c))
	}

	// If template is set, read stdin lines and generate commands
	if template != "" {
		lines, err := readStdinLines()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading stdin: %v\n", err)
			os.Exit(1)
		}
		if len(lines) == 0 {
			fmt.Fprintf(os.Stderr, "Error: --template requires piped input\n")
			os.Exit(1)
		}
		expanded, err := ExpandTemplate(template, lines)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		entries = append(entries, expanded...)
	}

	if len(entries) == 0 {
		usage(os.Stderr)
		os.Exit(1)
	}

	if err := CheckUniqueTitles(entries); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	r := NewRunner(entries, os.Stdout, streamOutput)
	r.plain = !term.IsTerminal(int(os.Stdout.Fd()))

	if !r.Run() {
		if slices.Contains(r.Statuses, StatusKilled) {
			os.Exit(130) // interrupted, like other tools on Ctrl-C
		}
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "Usage: choir [-o|--output] [-t|--template <template>] <[title::]command1> ...\n")
	fmt.Fprintf(w, "  Template: use '%%%%' as placeholder for piped input lines\n")
	fmt.Fprintf(w, "  Template: use '{command}%%%%' to transform the value (e.g. {basename}%%%%)\n")
}

func readStdinLines() ([]string, error) {
	info, _ := os.Stdin.Stat()
	if info.Mode()&os.ModeCharDevice != 0 {
		return nil, nil
	}
	var lines []string
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, scanner.Err()
}
