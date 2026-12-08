# choir

A CLI utility that runs multiple shell commands in parallel with live status updates.

Choir is Unix-only (macOS/Linux). It uses process groups and pseudo-terminals.

## Installation

```bash
git clone https://github.com/Ajibaji/choir.git
cd choir
go install .
```

Or build locally:

```bash
go build -o choir .
```

## Usage

```bash
choir [flags] <command1> [command2] ...
```

### Flags

| Flag | Description |
|------|-------------|
| `-o`, `--output` | Stream stdout from commands (stderr is always shown) |
| `-t`, `--template` | Command template with `%%` placeholder for piped input |
| `-h`, `--help` | Show usage |
| `--` | End option parsing; remaining arguments are commands |

Options may use `--flag=value` or `-t=value` forms. Short flags can be combined; for example, `-oh` combines output and help. In a cluster, `-t` must be last, as it consumes the next argument: `-ot 'echo %%'`.

### Custom Titles

Assign a custom title to any command using the `title::command` syntax:

```bash
choir "Build::make build" "Test::go test ./..." "Lint::golangci-lint run"
```

Titles must be unique. If no title is provided, the command itself is used as the title. Only the first `::` splits, so a command that contains `::` needs a title: `"Dump::perl -MData::Dumper -e 1"`.

Empty titles and empty or whitespace-only commands are rejected.

Input lines are trimmed and blank lines are skipped. With a title template, `{cmd}` transforms the input once to form the title and once to form the command.

### Output Streaming

Stderr is always displayed above the status list. Use `-o` to also stream stdout:

```bash
choir -o "Build::make build" "Test::go test -v ./..."
```

Output lines are labelled with colour-coded command titles and displayed in real-time order.

For `-o`, choir gives each command a pseudo-terminal (pty) sized to the output column. The pty is resized when the terminal window changes. If no pty is available, choir falls back to pipes.

Command stdin is not the pty. It is `/dev/null`, so prompts fail instead of hanging. A command that needs the terminal size should read it from the pty on stdout, `stty size <&1`, not from stdin. `tput cols` works as is.

### Escape and Colour Handling

Control and escape sequences in output (stdout and stderr) are stripped, and a carriage return keeps only the text after it, so progress bars show their last state. When stdout is a terminal, SGR colour sequences are kept. On a pipe or redirected output, no terminal escape sequences or colour are emitted.

### Templates

Pipe input lines to generate parallel commands from a template. Each line replaces `%%`:

```bash
cat servers.txt | choir --template "ssh %% 'uptime'"
```

```bash
echo -e "fmt\nvet\ntest" | choir -t "go %% ./..."
```

The template value is shell-quoted, so spaces and special characters stay literal. Piped values are never split at `::`.

Use `{command}%%` to insert the output of `command <value>`, for example `{basename}%%`. A custom title works too:

```bash
ls src/*.go | choir -t "{basename}%%::gofmt -l %%"
```

Templates can be combined with other flags:

```bash
ls *.json | choir -o -t "jq '.' %%"
```

If a template is provided, piped input is required; an empty or whitespace-only title or command after expansion is rejected.

## Shell Behaviour

Commands run through `sh` (`/bin/sh`), not `$SHELL`. Aliases and shell functions from your interactive shell are therefore unavailable.

Anything that asks for input, such as an SSH host-key prompt or a sudo password, fails rather than hanging. If a command leaves a background job running (for example, `server &`), choir stops waiting for its output shortly after the command itself exits.

## Display

```
Build                │ compiled successfully
Test                 │ FAIL: TestFoo
─────────────────────────────────────────────────────────
Build                                             ✅️
Test                                              ❌
Lint                                              ⠹
```

- Commands are listed with their status on the right
- Long titles are cut to fit the column
- Status indicators: spinner (running), ✅️ (success), ❌ (failure), ☠️ (killed by a signal)
- Output labels are padded and colour-coded per command
- The display overwrites in place; scrollback contains only the final state
- When stdout is not a terminal, output lines are printed whole and without colour as they arrive, and the status list is printed once at the end
- The final reprint keeps only the last 1000 output lines

## Exit Code

- `0`: all commands succeeded
- `1`: any command failed or argument/template validation failed
- `130`: interrupted by Ctrl-C, SIGTERM, SIGHUP, or SIGQUIT

## Development

```bash
gofmt -l .
go vet ./...
go test -race -v -timeout 30s ./...
```
