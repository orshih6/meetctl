// Package claude runs prompts through the locally installed Claude Code CLI,
// using the Claude Agent SDK for Go (github.com/orshih6/claude-agent-sdk-go).
// Going through Claude Code means meetctl uses the Claude subscription that
// CLI is logged in with, and needs no API key of its own.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"

	sdk "github.com/orshih6/claude-agent-sdk-go"
)

// DefaultModel is the model meetctl asks Claude Code for. "opus" is Claude
// Code's alias for the newest Opus, so it follows upgrades without a
// release of meetctl.
const DefaultModel = "opus"

// Request is one prompt and the instructions it runs under.
type Request struct {
	// System replaces Claude Code's own system prompt for this call, so the
	// model does the task asked rather than act as a coding agent.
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

	// transport replaces the CLI subprocess in tests.
	transport sdk.Transport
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
	if c.Binary == "" {
		if _, err := sdk.FindCLI(); err == nil {
			return nil
		}
	} else if _, err := exec.LookPath(c.Binary); err == nil {
		return nil
	}
	return fmt.Errorf("%s (Claude Code) not found in PATH; install it from https://claude.com/claude-code and log in once by running `claude`", c.binary())
}

// options returns the SDK options for req. Every option here keeps the call
// a plain completion: no tools (so it can never touch files or run
// commands), no MCP servers, no user/project settings or hooks, and no
// saved session. ANTHROPIC_API_KEY is removed so the call is billed to the
// logged-in subscription even when a key happens to be exported in the
// shell: meetctl promises not to use API keys, and an exported key would
// silently take precedence.
func (c CLI) options(req Request, cwd string, stderr func(string)) (*sdk.Options, error) {
	o := &sdk.Options{
		Model:           c.model(),
		Tools:           []string{},
		PersistSession:  sdk.Bool(false),
		StrictMCPConfig: true,
		SettingSources:  []sdk.SettingSource{},
		UnsetEnv:        []string{"ANTHROPIC_API_KEY"},
		// Under launchd or cron no shell exports the setup-token: read it
		// from its file. An exported token or CLAUDE_CONFIG_DIR wins.
		OAuthTokenFile: sdk.DefaultOAuthTokenFile,
		Effort:         c.Effort,
		Cwd:            cwd,
		Stderr:         stderr,
		Transport:      c.transport,
	}
	if c.Binary != "" {
		o.CLIPath = c.Binary
	}
	if req.System != "" {
		o.SystemPrompt = sdk.SystemPromptText(req.System)
	} else {
		o.SystemPrompt = sdk.SystemPromptPreset{} // Claude Code's own, as `claude -p` gives
	}
	if len(req.Schema) > 0 {
		var schema map[string]any
		if err := json.Unmarshal(req.Schema, &schema); err != nil {
			return nil, fmt.Errorf("invalid schema: %w", err)
		}
		o.OutputFormat = map[string]any{"type": "json_schema", "schema": schema}
	}
	return o, nil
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

	var mu sync.Mutex
	var stderr []string
	opts, err := c.options(req, dir, func(line string) {
		mu.Lock()
		stderr = append(stderr, line)
		mu.Unlock()
	})
	if err != nil {
		return "", err
	}

	res, err := sdk.Run(ctx, req.Prompt, opts)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var re *sdk.ResultError
		if errors.As(err, &re) {
			// Claude Code explained the failure itself (a usage limit, a
			// login problem): that beats the exit status.
			msg := strings.TrimSpace(re.Result)
			if msg == "" {
				msg = strings.Join(re.Errors, "; ")
			}
			if msg == "" {
				msg = re.Subtype
			}
			hint := ""
			if sdk.IsAuthError(err) {
				hint = " (run `claude` once and log in with your Claude account)"
			}
			return "", fmt.Errorf("%w: %s%s", errResultReported, msg, hint)
		}
		mu.Lock()
		out := strings.TrimSpace(strings.Join(stderr, "\n"))
		mu.Unlock()
		if out != "" {
			return "", fmt.Errorf("claude: %w: %s", err, tail(out, 400))
		}
		return "", fmt.Errorf("claude: %w", err)
	}

	if len(req.Schema) > 0 {
		raw, err := sdk.StructuredJSON(res)
		if err != nil || string(raw) == "null" {
			return "", errors.New("claude returned no structured output")
		}
		return string(raw), nil
	}
	return res.Result, nil
}

// errResultReported marks a failure Claude Code itself explained in its
// result (a usage limit, a login problem), whose message is more useful
// than the process's exit status.
var errResultReported = errors.New("claude reported an error")

// tail keeps the last n characters of s, which is where a CLI's error
// usually is. It counts runes so a Cyrillic message is never cut mid-letter.
func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}
