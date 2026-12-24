package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thinkingscript/cli/internal/approval"
	"github.com/thinkingscript/cli/internal/provider"
	"github.com/thinkingscript/cli/internal/sandbox"
	"github.com/thinkingscript/cli/internal/tools"
	"github.com/thinkingscript/cli/internal/trace"
)

// scriptedProvider replays canned responses and records what it was asked.
type scriptedProvider struct {
	responses []*provider.ChatResponse
	calls     []provider.ChatParams
	onCall    func(n int)
}

func (p *scriptedProvider) Chat(_ context.Context, params provider.ChatParams) (*provider.ChatResponse, error) {
	n := len(p.calls)
	params.Messages = append([]provider.Message(nil), params.Messages...)
	p.calls = append(p.calls, params)
	if p.onCall != nil {
		p.onCall(n)
	}
	return p.responses[n], nil
}

func newTestAgent(t *testing.T, p provider.Provider) (*Agent, string) {
	t.Helper()
	dir := t.TempDir()
	memories := filepath.Join(dir, "memories")
	workspace := filepath.Join(dir, "workspace")
	for _, d := range []string{memories, workspace} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	memoryJS := filepath.Join(dir, "memory.js")
	registry := tools.NewRegistry(approval.NewApprover(dir, dir), nil, dir, dir, workspace, memories, memoryJS, "test")
	a := New(p, registry, "test-model", "medium", 1000, 5, "test", dir, workspace, memories, memoryJS, "persist", "", nil)
	return a, memories
}

func stdoutCall(id, text string) provider.ContentBlock {
	input, _ := json.Marshal(map[string]string{"content": text})
	return provider.NewToolUseBlock(id, "write_stdout", input)
}

// The model rewrites its memories mid-run. The system prompt must not change
// under the conversation when it does: providers reject an edited prefix once
// reasoning has been replayed, and it would defeat prompt caching.
func TestSystemPromptIsStableAcrossTheRun(t *testing.T) {
	p := &scriptedProvider{responses: []*provider.ChatResponse{
		{StopReason: "tool_use", Content: []provider.ContentBlock{stdoutCall("t1", "")}, Native: "turn-1"},
		{StopReason: "end_turn", Content: []provider.ContentBlock{provider.NewTextBlock("done")}},
	}}
	a, memories := newTestAgent(t, p)
	if err := os.WriteFile(filepath.Join(memories, "before.md"), []byte("known at start"), 0600); err != nil {
		t.Fatal(err)
	}
	p.onCall = func(n int) {
		if n == 0 {
			os.WriteFile(filepath.Join(memories, "during.md"), []byte("learned mid-run"), 0600)
		}
	}

	if err := a.Run(context.Background(), "say nothing"); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(p.calls) != 2 {
		t.Fatalf("provider called %d times, want 2", len(p.calls))
	}
	if !strings.Contains(p.calls[0].System, "known at start") {
		t.Error("system prompt is missing the memories that existed at start")
	}
	if p.calls[0].System != p.calls[1].System {
		t.Error("system prompt changed between steps of one run")
	}

	// The assistant turn goes back in the provider's own form.
	history := p.calls[1].Messages
	if len(history) != 3 || history[1].Native != "turn-1" {
		t.Errorf("history = %+v, want the assistant turn replayed with its native form", history)
	}
	if got := history[2].Content[0]; got.Type != "tool_result" || got.ToolUseIDRef != "t1" {
		t.Errorf("tool result = %+v, want the result for t1", got)
	}
}

// A turn cut off at the token limit can end in a half-written tool call.
func TestCutOffTurnRunsNoTools(t *testing.T) {
	p := &scriptedProvider{responses: []*provider.ChatResponse{
		{StopReason: "max_tokens", Content: []provider.ContentBlock{stdoutCall("t1", "partial")}},
	}}
	a, _ := newTestAgent(t, p)

	err := a.Run(context.Background(), "say something")
	if err == nil || !strings.Contains(err.Error(), "max_tokens") {
		t.Fatalf("Run() error = %v, want a max_tokens error", err)
	}
	if len(p.calls) != 1 {
		t.Errorf("provider called %d times, want 1 (the cut-off call must not be answered)", len(p.calls))
	}
}

// The budget covers the whole run. A step that is already paid for is acted
// on; the step after it is refused.
func TestBudgetStopsTheRun(t *testing.T) {
	step := func(id string) *provider.ChatResponse {
		return &provider.ChatResponse{
			StopReason: "tool_use",
			Content:    []provider.ContentBlock{stdoutCall(id, "")},
			Usage:      provider.Usage{InputTokens: 500, OutputTokens: 100},
		}
	}
	p := &scriptedProvider{responses: []*provider.ChatResponse{step("t1"), step("t2"), step("t3"), step("t4")}}
	a, _ := newTestAgent(t, p)
	a.budget = NewBudget(1000)

	err := a.Run(context.Background(), "loop")
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("Run() error = %v, want the budget error", err)
	}
	if len(p.calls) != 2 {
		t.Errorf("provider called %d times, want 2 (1,200 tokens spent against a 1,000 budget)", len(p.calls))
	}
	if !strings.Contains(err.Error(), "THINKINGSCRIPT__BUDGET") {
		t.Errorf("error = %q, want it to say how to raise the limit", err)
	}
}

func TestAskSharesTheBudget(t *testing.T) {
	p := &scriptedProvider{responses: []*provider.ChatResponse{
		{StopReason: "end_turn", Content: []provider.ContentBlock{provider.NewTextBlock("  blue \n")},
			Usage: provider.Usage{InputTokens: 90, OutputTokens: 10}},
		{StopReason: "end_turn", Content: []provider.ContentBlock{provider.NewTextBlock("never")}},
	}}
	created := 0
	budget := NewBudget(100)
	ask := NewAsker(func() (provider.Provider, error) { created++; return p, nil }, "m", "low", 500, budget)
	if created != 0 {
		t.Error("the provider was created before anything asked")
	}

	files := []sandbox.File{{Name: "sky.png", MediaType: "image/png", Data: []byte{1}}}
	answer, err := ask(context.Background(), "what colour?", files)
	if err != nil || answer != "blue" {
		t.Fatalf("ask() = %q, %v; want the trimmed answer", answer, err)
	}
	call := p.calls[0]
	if len(call.Tools) != 0 {
		t.Error("agent.ask must not hand the model any tools")
	}
	blocks := call.Messages[0].Content
	if len(blocks) != 2 || blocks[0].Type != "file" || blocks[0].FileName != "sky.png" || blocks[1].Text != "what colour?" {
		t.Errorf("asked with %+v, want the file then the question", blocks)
	}

	// 100 tokens spent against a budget of 100: the next question is refused
	// without a call.
	if _, err := ask(context.Background(), "again?", nil); !errors.Is(err, ErrBudget) {
		t.Errorf("second ask error = %v, want the budget error", err)
	}
	if len(p.calls) != 1 || created != 1 {
		t.Errorf("calls = %d, providers created = %d; want 1 and 1", len(p.calls), created)
	}
}

func TestBudgetWithNoLimit(t *testing.T) {
	b := NewBudget(-1)
	if err := b.Spend(provider.Usage{InputTokens: 1 << 40}); err != nil {
		t.Errorf("unlimited budget refused: %v", err)
	}
}

// A run records the model's notes, each tool call and its result, so another
// program can read how the answer was reached.
func TestRunIsRecordedInTheTranscript(t *testing.T) {
	p := &scriptedProvider{responses: []*provider.ChatResponse{
		{
			Content:    []provider.ContentBlock{provider.NewTextBlock("printing the greeting"), stdoutCall("t1", "hi\n")},
			StopReason: "tool_use",
			Usage:      provider.Usage{InputTokens: 10, OutputTokens: 5},
		},
		{Content: []provider.ContentBlock{provider.NewTextBlock("done")}, StopReason: "end_turn"},
	}}
	a, _ := newTestAgent(t, p)
	rec, err := trace.Open(t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	a.SetTrace(rec)
	a.registry.SetTrace(rec)
	a.resumeContext = RequestedPrefix + "the greeting should be lower case"

	if err := a.Run(context.Background(), "say hi"); err != nil {
		t.Fatal(err)
	}
	rec.Close()

	prompt := p.calls[0].Messages[0].Content[0].Text
	if !strings.Contains(prompt, "the greeting should be lower case") || !strings.Contains(prompt, filepath.Join(a.thoughtDir, "runs")) {
		t.Fatalf("a requested fix should reach the model with a pointer to past runs:\n%s", prompt)
	}

	data, _ := os.ReadFile(rec.Path())
	var events []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad line: %s", line)
		}
		events = append(events, ev["event"].(string))
	}
	want := "agent step tool stdout tool_result step"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("events:\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(string(data), "printing the greeting") {
		t.Fatalf("the model's note is missing: %s", data)
	}
}

func TestBudgetCountsNestedRuns(t *testing.T) {
	b := NewBudget(1000)
	if b.Remaining() != 1000 {
		t.Fatalf("remaining = %d", b.Remaining())
	}
	b.Add(400)
	if b.Remaining() != 600 || b.Used() != 400 {
		t.Fatalf("after a nested run: remaining %d, used %d", b.Remaining(), b.Used())
	}
	b.Add(700)
	if b.Remaining() != 0 || !errors.Is(b.Check(), ErrBudget) {
		t.Fatal("a nested run that overspends must exhaust the budget")
	}
	if NewBudget(-1).Remaining() != -1 {
		t.Fatal("no limit should be passed on as no limit")
	}
}
