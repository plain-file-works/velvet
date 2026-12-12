package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// runCommands defines the non-interactive command runner.
var runCommands = Tool{
	Type: "function", Name: "run_commands",
	Description: "Run non-interactive shell commands from the root of the workspace. " +
		"Use for listing files, checking git status, running builds, executing tests, etc. " +
		"Commands must be non-interactive. Commands that require follow-up input like pagers should be skipped or used with supported flags/env (e.g. git --no-pager, --non-interactive) to bypass the interaction steps. " +
		"Commands should be properly shell-escaped and targeted to avoid error or timeout. Include multiple commands in the same call when they are independent complete shell commands and safe to run concurrently; multiline scripts and heredocs must be a single command string. When independent reads, searches, or edits are also needed, call those tools in the same response. " +
		"Output beyond ~48k characters is middle-truncated (start and end preserved); pipe through grep/head/tail when you need specific sections of large output. " +
		"For long-running commands, run them in background and redirect output to a tmp file that you can read from later.",
	Parameters: json.RawMessage(`{"type":"object","properties":{"commands":{"type":"array","minItems":1,"items":{"type":"string","description":"The non-interactive shell command to execute - MUST keep input short and concise (within 12000 characters) to avoid timeouts."},"description":"Array of complete shell command strings to execute."}},"required":["commands"],"additionalProperties":false}`),
	Run:        executeCommands,
}

// commandSpec distinguishes shell source from a direct executable and its argument vector.
type commandSpec struct {
	command string
	args    []string
	direct  bool
}

// parseCommands normalizes supported input shapes and preserves direct argv execution where
// requested.
func parseCommands(raw json.RawMessage) ([]commandSpec, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	if obj, ok := value.(map[string]any); ok {
		if entries, ok := obj["commands"]; ok {
			value = entries
		} else if cmd, ok := obj["cmd"]; ok {
			value = cmd
		}
	}
	entries, batch := value.([]any)
	if !batch {
		entries = []any{value}
	}
	if len(entries) == 0 {
		return nil, errors.New("run_commands requires at least one command; the commands list was empty")
	}
	var specs []commandSpec
	for _, entry := range entries {
		if text, ok := entry.(string); ok {
			specs = append(specs, commandSpec{command: text})
			continue
		}
		obj, ok := entry.(map[string]any)
		if !ok {
			return nil, errors.New("expected command string or object")
		}
		name, ok := obj["command"].(string)
		if !ok || name == "" {
			return nil, errors.New("expected command")
		}
		spec := commandSpec{command: name, direct: batch}
		if v, ok := obj["args"]; ok {
			args, ok := v.([]any)
			if !ok {
				return nil, errors.New("expected argv array")
			}
			spec.direct = true
			for _, v := range args {
				arg, ok := v.(string)
				if !ok {
					return nil, errors.New("expected string argument")
				}
				spec.args = append(spec.args, arg)
			}
		}
		specs = append(specs, spec)
	}
	return joinHeredocs(specs), nil
}

var heredocStart = regexp.MustCompile(`(?:^|[^<])<<-?\s*(?:"([^"]+)"|'([^']+)'|([A-Za-z0-9_./-]+))`)

// joinHeredocs combines heredocs split across adjacent command entries.
func joinHeredocs(specs []commandSpec) []commandSpec {
	var out []commandSpec
	for i := 0; i < len(specs); i++ {
		spec := specs[i]
		if !spec.direct {
			match := heredocStart.FindStringSubmatch(spec.command)
			if len(match) > 0 {
				delimiter := strings.Join(match[1:], "")
				for j := i + 1; j < len(specs) && !specs[j].direct; j++ {
					if strings.TrimSpace(specs[j].command) == delimiter {
						var lines []string
						for _, line := range specs[i : j+1] {
							lines = append(lines, line.command)
						}
						spec.command = strings.Join(lines, "\n")
						i = j
						break
					}
				}
			}
		}
		out = append(out, spec)
	}
	return out
}

// executeCommands runs independent commands concurrently and encodes their individual outcomes in
// input order.
func executeCommands(ctx context.Context, dir string, raw json.RawMessage) (Result, error) {
	specs, err := parseCommands(raw)
	if err != nil {
		return Result{}, err
	}
	ops := make([]operation, len(specs))
	var group sync.WaitGroup
	for i, spec := range specs {
		// Execute one independent command and store its outcome at the original input index.
		group.Go(func() { ops[i] = executeCommand(ctx, dir, spec) })
	}
	group.Wait()
	b, err := json.Marshal(ops)
	return Result{Text: string(b)}, err
}

// executeCommand runs one non-interactive process in the chat directory, captures both streams and
// reports timeout, cancellation or exit status.
func executeCommand(parent context.Context, dir string, spec commandSpec) operation {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	query := spec.command
	for _, arg := range spec.args {
		if strings.ContainsAny(arg, " \t\r\n\"") {
			arg = strconv.Quote(arg)
		}
		query += " " + arg
	}
	units := utf16.Encode([]rune(query))
	// Keep the operation label short. The saved tool arguments contain the full command.
	if len(units) > 200 {
		query = fmt.Sprintf("%s ... [command truncated: %d more chars; full command is in the tool call input]", string(utf16.Decode(units[:200])), len(units)-200)
	}
	op := operation{Query: query}
	var cmd *exec.Cmd
	// Structured commands preserve argument boundaries. String commands use
	// Bash because pipelines and redirections are part of that input form.
	if spec.direct {
		cmd = exec.CommandContext(ctx, spec.command, spec.args...)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/bash", "-c", spec.command)
	}
	cmd.Dir = dir
	// Cancel the whole process group so children waiting behind the shell also stop.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Stop the entire command group on cancellation and tolerate a group that has already exited.
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	var stdout, stderr commandOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	stdout.finish()
	stderr.finish()
	output := stdout.units()
	if stderr.total > 0 {
		output = append(output, utf16.Encode([]rune("\n[stderr]\n"))...)
		output = append(output, stderr.units()...)
	}
	total := stdout.total + stderr.total
	// Apply the visible limit after combining both streams. The retained
	// beginning and end leave the command's setup and final diagnostics visible.
	if len(output) > commandOutputLimit || total > commandOutputLimit {
		op.Result = fmt.Sprintf("%s\n[... output truncated: %d chars total. Refine the command (grep, head, tail) to view the elided middle ...]\n%s", string(utf16.Decode(output[:commandOutputLimit/2])), total, string(utf16.Decode(output[len(output)-commandOutputLimit/2:])))
	} else {
		op.Result = string(utf16.Decode(output))
	}
	op.Success = err == nil
	if err != nil {
		switch {
		case ctx.Err() != nil:
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				op.Error = "Command failed: Command timed out after 30000ms"
			} else {
				op.Error = "Command failed: " + ctx.Err().Error()
			}
		case cmd.ProcessState != nil:
			op.Error = fmt.Sprintf("Command exited with code %d", cmd.ProcessState.ExitCode())
			op.Result = "[" + op.Error + "]\n" + op.Result
		default:
			op.Error = "Command failed: " + err.Error()
		}
	}
	return op
}

// commandOutputLimit bounds the visible result in UTF-16 units.
const commandOutputLimit = 48_000

// Keep bounded head and tail buffers while decoding arbitrary pipe chunk boundaries.
type commandOutput struct {
	head, tail  []uint16
	total, next int
	partial     []byte
}

// add appends the UTF-16 units of a decoded rune to the retained head or rolling tail.
func (o *commandOutput) add(r rune) {
	for _, u := range utf16.Encode([]rune{r}) {
		o.total++
		if len(o.head) < commandOutputLimit/2 {
			o.head = append(o.head, u)
		} else if len(o.tail) < commandOutputLimit/2 {
			o.tail = append(o.tail, u)
		} else {
			o.tail[o.next] = u
			// Overwrite the oldest tail unit, wrapping to the start of the ring.
			o.next = (o.next + 1) % len(o.tail)
		}
	}
}

// Write decodes pipe output incrementally, carrying incomplete UTF-8 sequences across write
// boundaries.
func (o *commandOutput) Write(p []byte) (int, error) {
	n := len(p)
	if len(o.partial) > 0 {
		p = append(o.partial, p...)
		o.partial = nil
	}
	for len(p) > 0 {
		if !utf8.FullRune(p) {
			o.partial = append([]byte(nil), p...)
			break
		}
		r, size := utf8.DecodeRune(p)
		o.add(r)
		p = p[size:]
	}
	return n, nil
}

// finish accounts for an incomplete final UTF-8 sequence before the output is rendered.
func (o *commandOutput) finish() {
	if len(o.partial) > 0 {
		o.add(utf8.RuneError)
		o.partial = nil
	}
}

// units returns the retained UTF-16 prefix and suffix, unwinding the tail ring into chronological
// order.
func (o *commandOutput) units() []uint16 {
	out := append([]uint16(nil), o.head...)
	out = append(out, o.tail[o.next:]...)
	return append(out, o.tail[:o.next]...)
}
