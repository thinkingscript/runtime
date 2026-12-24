package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/thinkingscript/cli/internal/provider"
	"github.com/thinkingscript/cli/internal/sandbox"
)

// ErrBudget is returned when a run has used up its token budget.
var ErrBudget = errors.New("token budget used up")

// Budget caps the tokens one run may spend across every model call it makes:
// the agent's own steps and any agent.ask calls. It is a setting of the person
// running the thought, never of the thought itself.
type Budget struct {
	mu    sync.Mutex
	limit int64 // <= 0 means no limit
	used  int64
}

func NewBudget(limit int64) *Budget { return &Budget{limit: limit} }

// Check fails if the budget is already spent, before a call is made.
func (b *Budget) Check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.check()
}

// Spend records a call's usage and fails if that takes the run over budget.
func (b *Budget) Spend(u provider.Usage) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used += u.Total()
	return b.check()
}

func (b *Budget) check() error {
	if b.limit > 0 && b.used >= b.limit {
		return fmt.Errorf("%w: %d of %d tokens — raise \"budget\" in config.json or THINKINGSCRIPT__BUDGET to allow more", ErrBudget, b.used, b.limit)
	}
	return nil
}

// Add counts tokens spent on this run's behalf by a thought it started.
func (b *Budget) Add(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used += n
}

// Remaining is what is left to spend, or -1 when there is no limit.
func (b *Budget) Remaining() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return -1
	}
	return max(b.limit-b.used, 0)
}

// Used returns the tokens spent so far.
func (b *Budget) Used() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

const askSystemPrompt = `You are answering one question from a running script.
The script uses your reply directly as data, so reply with only the answer: no
preamble, no explanation of your reasoning, no offers of further help. If the
question asks for a format (JSON, a single word, a number), reply in exactly
that format and nothing else. If you cannot answer, say so in one short line.`

// NewAsker builds the function behind agent.ask: one question, one answer,
// from the same model the thought runs on. getProvider is called on first use,
// so a thought that never asks needs no credentials.
func NewAsker(getProvider func() (provider.Provider, error), model, effort string, maxTokens int, budget *Budget) func(context.Context, string, []sandbox.File) (string, error) {
	var (
		once sync.Once
		p    provider.Provider
		perr error
	)
	return func(ctx context.Context, prompt string, files []sandbox.File) (string, error) {
		once.Do(func() { p, perr = getProvider() })
		if perr != nil {
			return "", perr
		}
		if err := budget.Check(); err != nil {
			return "", err
		}

		blocks := make([]provider.ContentBlock, 0, len(files)+1)
		for _, f := range files {
			blocks = append(blocks, provider.NewFileBlock(f.Name, f.MediaType, f.Data))
		}
		blocks = append(blocks, provider.NewTextBlock(prompt))

		resp, err := p.Chat(ctx, provider.ChatParams{
			Model:     model,
			System:    askSystemPrompt,
			Messages:  []provider.Message{provider.NewUserMessage(blocks...)},
			MaxTokens: maxTokens,
			Effort:    effort,
		})
		if err != nil {
			return "", err
		}
		// The answer was paid for, so return it even if it used up the budget;
		// the next call is the one that fails.
		_ = budget.Spend(resp.Usage)
		if resp.StopReason == "max_tokens" {
			return "", fmt.Errorf("the answer was cut off at max_tokens (%d)", maxTokens)
		}

		var answer strings.Builder
		for _, block := range resp.Content {
			if block.Type == "text" {
				answer.WriteString(block.Text)
			}
		}
		return strings.TrimSpace(answer.String()), nil
	}
}
