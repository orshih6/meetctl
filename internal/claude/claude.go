// Package claude runs prompts through the locally installed Claude Code CLI
// (`claude -p`). Going through Claude Code means meetctl uses the Claude
// subscription that CLI is logged in with, and needs no API key of its own.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// DefaultModel is the model meetctl asks Claude Code for. "opus" is Claude
// Code's alias for the newest Opus, so it follows upgrades without a
// release of meetctl.
const DefaultModel = "opus"

// Request is one prompt and the instructions it runs under.
type Request struct {
	// System replaces Claude Code's own system prompt for this call, so the
	// model is a subtitle translator rather than a coding agent.
	System string
	// Prompt is the user message.
	Prompt string
	// Schema, when set, is a JSON Schema the reply must satisfy. The reply
	// is then that JSON document rather than free text.
	Schema json.RawMessage
}

// Completer answers one Request. The pipeline depends on
// this rather than on CLI, so their tests can substitute a fake.
type Completer interface {
	Complete(ctx context.Context, req Request) (string, error)
}

// CLI is a Completer backed by the `claude` binary.
type CLI struct {
	// Binary is the Claude Code executable; empty means "claude" on PATH.
	Binary string
	// Model is passed to --model; empty means DefaultModel.
	Model string
	// Effort is passed to --effort when set (low, medium, high, ...).
	Effort string
}

func (c CLI) binary() string {
	if c.Binary != "" {
		return c.Binary
	}
	return "claude"
}

func (c CLI) model() string {
	if c.Model != "" {
		return c.Model
	}
	return DefaultModel
}

// CheckAvailable returns an error explaining how to install Claude Code if
// the binary cannot be found.
func (c CLI) CheckAvailable() error {
	if _, err := exec.LookPath(c.binary()); err != nil {
		return fmt.Errorf("%s (Claude Code) not found in PATH; install it from https://claude.com/claude-code and log in once by running `claude`", c.binary())
	}
	return nil
}

// buildArgs returns the claude flags for req. Every flag here keeps the
// call a plain completion: no tools (so it can never touch files or run
// commands), no MCP servers, no user/project settings or hooks, and no
// saved session.
func (c CLI) buildArgs(req Request) []string {
	args := []string{
		"-p",
		"--model", c.model(),
		"--output-format", "json",
		"--tools", "",
		"--no-session-persistence",
		"--strict-mcp-config",
		"--setting-sources", "",
	}
	if req.System != "" {
		args = append(args, "--system-prompt", req.System)
	}
	if len(req.Schema) > 0 {
		args = append(args, "--json-schema", string(req.Schema))
	}
	if c.Effort != "" {
		args = append(args, "--effort", c.Effort)
	}
	return args
}

// childEnv is the environment claude runs with. ANTHROPIC_API_KEY is
// removed so the call is billed to the logged-in subscription even when a
// key happens to be exported in the shell: meetctl promises not to use
// API keys, and an exported key would silently take precedence.
func childEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// Complete implements Completer.
func (c CLI) Complete(ctx context.Context, req Request) (string, error) {
	// A scratch working directory keeps any CLAUDE.md in the caller's
	// directory out of the prompt.
	dir, err := os.MkdirTemp("", "meetctl-claude-")
	if err != nil {
		return "", fmt.Errorf("creating claude working directory: %w", err)
	}
	defer os.RemoveAll(dir)

	cmd := exec.CommandContext(ctx, c.binary(), c.buildArgs(req)...)
	cmd.Dir = dir
	cmd.Env = childEnv()
	cmd.Stdin = strings.NewReader(req.Prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	text, parseErr := parseResult(stdout.Bytes(), len(req.Schema) > 0)
	if parseErr == nil {
		return text, nil
	}
	if runErr != nil && !errors.Is(parseErr, errResultReported) {
		return "", fmt.Errorf("claude: %w: %s", runErr, tail(strings.TrimSpace(stderr.String()+"\n"+stdout.String()), 400))
	}
	return "", parseErr
}

// errResultReported marks a failure Claude Code itself explained in its
// result (a usage limit, a login problem), whose message is more useful
// than the process's exit status.
var errResultReported = errors.New("claude reported an error")

// result is the part of `claude -p --output-format json` meetctl reads.
type result struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

// parseResult extracts the reply from claude's JSON output: the structured
// output when a schema was requested, the result text otherwise.
func parseResult(data []byte, structured bool) (string, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return "", errors.New("claude printed nothing")
	}

	var r result
	if err := json.Unmarshal(data, &r); err != nil {
		return "", fmt.Errorf("parsing claude output: %w: %s", err, tail(string(data), 200))
	}

	if r.IsError || (r.Subtype != "" && r.Subtype != "success") {
		msg := strings.TrimSpace(r.Result)
		if msg == "" {
			msg = r.Subtype
		}
		hint := ""
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "login") || strings.Contains(lower, "api key") || strings.Contains(lower, "authenticat") {
			hint = " (run `claude` once and log in with your Claude account)"
		}
		return "", fmt.Errorf("%w: %s%s", errResultReported, msg, hint)
	}

	if structured {
		if len(r.StructuredOutput) == 0 || string(r.StructuredOutput) == "null" {
			return "", errors.New("claude returned no structured output")
		}
		return string(r.StructuredOutput), nil
	}
	return r.Result, nil
}

// tail keeps the last n characters of s, which is where a CLI's error
// usually is. It counts runes so a Cyrillic message is never cut mid-letter.
func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}
