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

type options struct {
	streamOutput bool
	template     string
	commands     []string
	help         bool
}

func parseArgs(args []string) (options, error) {
	var opts options
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			opts.commands = append(opts.commands, args[i+1:]...)
			break
		}
		if arg == "-" {
			opts.commands = append(opts.commands, arg)
			continue
		}

		switch arg {
		case "--output", "-o":
			opts.streamOutput = true
			continue
		case "--help", "-h":
			opts.help = true
			continue
		case "--template", "-t":
			if i+1 >= len(args) {
				return options{}, fmt.Errorf("--template requires a value")
			}
			i++
			opts.template = args[i]
			continue
		}

		if strings.HasPrefix(arg, "--template=") {
			value := strings.TrimPrefix(arg, "--template=")
			if value == "" {
				return options{}, fmt.Errorf("--template requires a value")
			}
			opts.template = value
			continue
		}
		if strings.HasPrefix(arg, "-t=") {
			value := strings.TrimPrefix(arg, "-t=")
			if value == "" {
				return options{}, fmt.Errorf("--template requires a value")
			}
			opts.template = value
			continue
		}
		if strings.HasPrefix(arg, "-t") && arg != "-t" {
			value := strings.TrimPrefix(arg, "-t")
			if value == "" {
				return options{}, fmt.Errorf("--template requires a value")
			}
			opts.template = value
			continue
		}

		if strings.HasPrefix(arg, "-") {
			cluster := strings.TrimPrefix(arg, "-")
			if cluster == "" {
				opts.commands = append(opts.commands, arg)
				continue
			}
			valid := true
			for j, r := range cluster {
				_ = j
				switch r {
				case 'o':
					opts.streamOutput = true
				case 'h':
					opts.help = true
				case 't':
					// A template flag must be the last flag in a cluster.
					if j != len(cluster)-1 {
						valid = false
					} else {
						if i+1 >= len(args) {
							return options{}, fmt.Errorf("--template requires a value")
						}
						i++
						opts.template = args[i]
					}
				default:
					valid = false
				}
				if !valid {
					break
				}
			}
			if !valid {
				return options{}, fmt.Errorf("unknown flag %q", arg)
			}
			continue
		}

		opts.commands = append(opts.commands, arg)
	}
	return opts, nil
}

func main() {
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		usage(os.Stderr)
		os.Exit(1)
	}
	if opts.help {
		usage(os.Stdout)
		os.Exit(0)
	}
	streamOutput := opts.streamOutput
	template := opts.template
	commands := opts.commands

	entries := make([]Entry, 0, len(commands))
	for _, c := range commands {
		entry, err := ParseEntry(c)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			usage(os.Stderr)
			os.Exit(1)
		}
		entries = append(entries, entry)
	}

	// If template is set, read stdin lines and generate commands
	if template != "" {
		info, err := os.Stdin.Stat()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading stdin: %v\n", err)
			os.Exit(1)
		}
		var lines []string
		if info.Mode()&os.ModeCharDevice == 0 {
			lines, err = readStdinLines(os.Stdin)
		}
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
	fmt.Fprintf(w, "Usage: choir [-o|--output] [-t|--template <template>] [--] <[title::]command1> ...\n")
	fmt.Fprintf(w, "  Template: use '%%%%' as placeholder for piped input lines\n")
	fmt.Fprintf(w, "  Template: use '{command}%%%%' to transform the value (e.g. {basename}%%%%)\n")
}

func readStdinLines(r io.Reader) ([]string, error) {
	var lines []string
	reader := bufio.NewReader(r)
	for {
		text, err := reader.ReadString('\n')
		if text != "" {
			line := strings.TrimSpace(strings.TrimSuffix(text, "\n"))
			if line != "" {
				lines = append(lines, line)
			}
		}
		if err != nil {
			if err == io.EOF {
				return lines, nil
			}
			return lines, err
		}
	}
}
