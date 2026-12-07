package claude

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	sdk "github.com/orshih6/claude-agent-sdk-go"
	"github.com/orshih6/claude-agent-sdk-go/claudetest"
)

func TestOptionsKeepTheCallAPlainCompletion(t *testing.T) {
	o, err := CLI{}.options(Request{System: "sys", Schema: json.RawMessage(`{"type":"object"}`)}, "/scratch", nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.Model != "opus" || o.Tools == nil || len(o.Tools) != 0 || o.PersistSession == nil || *o.PersistSession ||
		!o.StrictMCPConfig || o.SettingSources == nil || len(o.SettingSources) != 0 || o.Cwd != "/scratch" {
		t.Fatalf("not a plain completion: %+v", o)
	}
	if sp, ok := o.SystemPrompt.(sdk.SystemPromptText); !ok || string(sp) != "sys" {
		t.Fatalf("system prompt = %#v", o.SystemPrompt)
	}
	if o.OutputFormat["type"] != "json_schema" || o.OutputFormat["schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("schema not passed: %v", o.OutputFormat)
	}
	if len(o.UnsetEnv) != 1 || o.UnsetEnv[0] != "ANTHROPIC_API_KEY" {
		t.Fatalf("ANTHROPIC_API_KEY must be dropped: %v", o.UnsetEnv)
	}
	if o.Effort != "" {
		t.Fatal("effort passed without being asked for")
	}
	// the real command line the SDK builds from these options
	cmd, err := sdk.NewSubprocessTransport(&sdk.Options{CLIPath: "claude", Tools: o.Tools, Model: o.Model, PersistSession: o.PersistSession,
		StrictMCPConfig: true, SettingSources: o.SettingSources, SystemPrompt: o.SystemPrompt}).BuildCommand()
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(cmd, " ")
	for _, want := range []string{"--tools= ", "--model=opus", "--no-session-persistence", "--strict-mcp-config", "--setting-sources= ", "--system-prompt=sys"} {
		if !strings.Contains(line+" ", want) {
			t.Errorf("command lacks %q: %s", want, line)
		}
	}
}

func TestOptionsHonourModelEffortAndBinary(t *testing.T) {
	o, _ := CLI{Model: "sonnet", Effort: "low", Binary: "/opt/claude"}.options(Request{}, "", nil)
	if o.Model != "sonnet" || o.Effort != "low" || o.CLIPath != "/opt/claude" {
		t.Fatalf("%+v", o)
	}
	if _, ok := o.SystemPrompt.(sdk.SystemPromptPreset); !ok {
		t.Fatal("no System means Claude Code's own prompt, as `claude -p` gave")
	}
	if _, err := (CLI{}).options(Request{Schema: json.RawMessage("not json")}, "", nil); err == nil {
		t.Fatal("a broken schema must fail")
	}
}

func TestCompleteSendsThePromptAndReturnsTheResult(t *testing.T) {
	fake := claudetest.NewFakeCLI(func(p string) []map[string]any { return []map[string]any{claudetest.Result("ok")} })
	got, err := CLI{transport: fake}.Complete(context.Background(), Request{System: "be brief", Prompt: "Hello, Mongolia"})
	if err != nil || got != "ok" {
		t.Fatalf("got %q, %v", got, err)
	}
	if p := fake.Prompts(); len(p) != 1 || p[0] != "Hello, Mongolia" {
		t.Fatalf("prompts = %v", p)
	}
}

func TestCompleteRunsOutsideTheCallersDirectory(t *testing.T) {
	dir := t.TempDir()
	bin, record := dir+"/claude", dir+"/cwd"
	os.WriteFile(bin, []byte("#!/bin/sh\npwd > "+record+"\nexit 1\n"), 0o755)
	_, _ = CLI{Binary: bin}.Complete(context.Background(), Request{Prompt: "x"})
	cwd, err := os.ReadFile(record)
	if err != nil {
		t.Fatal("claude was not started")
	}
	wd, _ := os.Getwd()
	if got := strings.TrimSpace(string(cwd)); got == wd || !strings.Contains(got, "meetctl-claude-") {
		t.Errorf("claude ran in %s, want a scratch directory (a CLAUDE.md in the caller's directory would leak into the prompt)", got)
	}
}

func TestCompleteReturnsStructuredOutput(t *testing.T) {
	fake := claudetest.NewFakeCLI(func(string) []map[string]any {
		return []map[string]any{claudetest.StructuredResult(map[string]any{"lines": []string{"Сайн уу"}})}
	})
	got, err := CLI{transport: fake}.Complete(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(`{"type":"object"}`)})
	if err != nil || got != `{"lines":["Сайн уу"]}` {
		t.Fatalf("got %s, %v", got, err)
	}
	fake = claudetest.NewFakeCLI(func(string) []map[string]any { return []map[string]any{claudetest.Result("no json")} })
	if _, err := (CLI{transport: fake}).Complete(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(`{"type":"object"}`)}); err == nil || !strings.Contains(err.Error(), "no structured output") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompleteReportsClaudesOwnErrorOverTheExitStatus(t *testing.T) {
	fake := claudetest.NewFakeCLI(func(string) []map[string]any {
		return []map[string]any{claudetest.ErrorResult("Claude AI usage limit reached")}
	})
	fake.ExitError = claudetest.Exit(1)
	_, err := CLI{transport: fake}.Complete(context.Background(), Request{Prompt: "x"})
	if err == nil || !strings.Contains(err.Error(), "usage limit reached") || strings.Contains(err.Error(), "exit code") {
		t.Fatalf("err = %v, want the usage-limit message", err)
	}
	fake = claudetest.NewFakeCLI(func(string) []map[string]any {
		return []map[string]any{claudetest.ErrorResult("Not logged in · Please run /login")}
	})
	fake.ExitError = claudetest.Exit(1)
	if _, err := (CLI{transport: fake}).Complete(context.Background(), Request{Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "log in with your Claude account") {
		t.Fatalf("err = %v, want the login hint", err)
	}
}

func TestCompleteReportsACrashWithItsOutput(t *testing.T) {
	dir := t.TempDir()
	bin := dir + "/claude"
	os.WriteFile(bin, []byte("#!/bin/sh\necho 'segfault in the middle' >&2\nexit 2\n"), 0o755)
	_, err := CLI{Binary: bin}.Complete(context.Background(), Request{Prompt: "x"})
	if err == nil || !strings.Contains(err.Error(), "segfault in the middle") {
		t.Fatalf("err = %v, want it to carry the output", err)
	}
}

func TestCheckAvailable(t *testing.T) {
	if err := (CLI{Binary: "definitely-not-a-real-claude-binary"}).CheckAvailable(); err == nil {
		t.Error("CheckAvailable succeeded for a missing binary")
	}
}

func TestTail(t *testing.T) {
	if tail("Сайн байна уу", 4) != "…а уу" || tail("ok", 10) != "ok" {
		t.Fatal(tail("Сайн байна уу", 4))
	}
}
