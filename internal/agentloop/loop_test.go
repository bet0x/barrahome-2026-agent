package agentloop

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bet0x/barrahome-2026-agent/internal/moonshot"
)

// fakeModel replays scripted assistant turns and records what it was sent.
type fakeModel struct {
	turns     []*moonshot.Message
	calls     int
	seen      [][]moonshot.Message
	toolsSeen [][]moonshot.ToolDef
}

func (f *fakeModel) Stream(_ context.Context, msgs []moonshot.Message,
	tools []moonshot.ToolDef, _ int, onText func(string) error) (*moonshot.Message, error) {
	f.seen = append(f.seen, append([]moonshot.Message(nil), msgs...))
	f.toolsSeen = append(f.toolsSeen, tools)
	turn := f.turns[min(f.calls, len(f.turns)-1)]
	f.calls++
	if turn.Content != "" && onText != nil {
		if err := onText(turn.Content); err != nil {
			return nil, err
		}
	}
	return turn, nil
}

// alwaysToolCallModel requests a tool call on every turn where tools are
// offered. It only answers in prose once tools is empty, mirroring a real
// model that has nothing left to call — this is what makes the graceful-exit
// behavior in Run testable without special-casing round counts in the fake.
type alwaysToolCallModel struct {
	calls     int
	toolsSeen [][]moonshot.ToolDef
}

func (m *alwaysToolCallModel) Stream(_ context.Context, _ []moonshot.Message,
	tools []moonshot.ToolDef, _ int, onText func(string) error) (*moonshot.Message, error) {
	m.calls++
	m.toolsSeen = append(m.toolsSeen, tools)
	if len(tools) == 0 {
		msg := &moonshot.Message{Role: "assistant", Content: "No encontré nada relacionado."}
		if onText != nil {
			if err := onText(msg.Content); err != nil {
				return nil, err
			}
		}
		return msg, nil
	}
	return &moonshot.Message{
		Role: "assistant",
		ToolCalls: []moonshot.ToolCall{{
			ID:       fmt.Sprintf("call_%d", m.calls),
			Type:     "function",
			Function: moonshot.ToolCallFunc{Name: "search_content", Arguments: `{"query":"x"}`},
		}},
	}, nil
}

type fakeTools struct{ calls []string }

func (f *fakeTools) Call(name, args string) string {
	f.calls = append(f.calls, name+" "+args)
	return "TOOL_RESULT for " + name
}

func TestRunPlainAnswer(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", Content: "Hola, soy el agente."},
	}}
	var events []Event
	history, err := Run(context.Background(),
		Deps{Model: model, Tools: &fakeTools{}, MaxTokens: 512, MaxToolRounds: 4},
		nil, "hola", func(e Event) error {
			events = append(events, e)
			return nil
		})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// history must be user + assistant, ready to seed the next turn.
	if len(history) != 2 || history[0].Role != "user" || history[1].Role != "assistant" {
		t.Fatalf("history = %+v, want [user assistant]", history)
	}
	// The system prompt is sent upstream but not stored in history.
	if got := model.seen[0][0].Role; got != "system" {
		t.Errorf("first upstream message role = %q, want system", got)
	}
	var text strings.Builder
	for _, e := range events {
		if e.Kind == EventText {
			text.WriteString(e.Text)
		}
	}
	if text.String() != "Hola, soy el agente." {
		t.Errorf("streamed text = %q", text.String())
	}
}

func TestRunExecutesToolCallsAndFeedsResultsBack(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", ToolCalls: []moonshot.ToolCall{{
			ID:       "call_1",
			Type:     "function",
			Function: moonshot.ToolCallFunc{Name: "read_file", Arguments: `{"path":"cv.md"}`},
		}}},
		{Role: "assistant", Content: "Tu CV dice que eres SRE."},
	}}
	tools := &fakeTools{}
	var kinds []EventKind

	history, err := Run(context.Background(),
		Deps{Model: model, Tools: tools, MaxTokens: 512, MaxToolRounds: 4},
		nil, "que dice mi cv?", func(e Event) error {
			kinds = append(kinds, e.Kind)
			return nil
		})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(tools.calls) != 1 || !strings.Contains(tools.calls[0], "read_file") {
		t.Errorf("tool calls = %v, want one read_file", tools.calls)
	}
	// The second upstream call must include the tool result.
	if len(model.seen) != 2 {
		t.Fatalf("model called %d times, want 2", len(model.seen))
	}
	last := model.seen[1]
	var sawToolResult bool
	for _, m := range last {
		if m.Role == "tool" && strings.Contains(m.Content, "TOOL_RESULT") {
			sawToolResult = true
		}
	}
	if !sawToolResult {
		t.Errorf("second request missing the tool result: %+v", last)
	}
	// Lifecycle events let the terminal show progress.
	var sawStart, sawResult bool
	for _, k := range kinds {
		switch k {
		case EventToolStart:
			sawStart = true
		case EventToolResult:
			sawResult = true
		}
	}
	if !sawStart || !sawResult {
		t.Errorf("event kinds = %v, want tool_start and tool_result", kinds)
	}
	if history[len(history)-1].Content != "Tu CV dice que eres SRE." {
		t.Errorf("final history entry = %+v", history[len(history)-1])
	}
}

func TestRunStopsAtMaxToolRounds(t *testing.T) {
	// A model that always asks for another tool call must not loop forever:
	// once the round budget is spent, Run must force a final answer instead
	// of failing the turn.
	model := &alwaysToolCallModel{}
	tools := &fakeTools{}

	history, err := Run(context.Background(),
		Deps{Model: model, Tools: tools, MaxTokens: 512, MaxToolRounds: 3},
		nil, "loop", func(Event) error { return nil })
	if err != nil {
		t.Fatalf("Run: %v, want a graceful final answer instead of an error", err)
	}
	if len(tools.calls) > 3 {
		t.Errorf("tool executed %d times, want at most MaxToolRounds=3", len(tools.calls))
	}
	if got := history[len(history)-1].Content; got != "No encontré nada relacionado." {
		t.Errorf("final history entry = %+v, want the forced prose answer", history[len(history)-1])
	}
	// The final call, made once the round budget is exhausted, must offer no
	// tools — that's what guarantees the model has to answer rather than
	// merely being asked nicely to.
	if last := model.toolsSeen[len(model.toolsSeen)-1]; last != nil {
		t.Errorf("final upstream call tools = %v, want nil", last)
	}
	if model.calls != 4 {
		t.Errorf("model called %d times, want 3 tool rounds plus 1 final answer", model.calls)
	}
}

// TestRunHandlesTextAndToolCallsInSameTurn guards against a model that
// narrates ("Let me check...") in the same turn it requests a tool call: the
// text must still stream and the tool call must still run and get answered.
func TestRunHandlesTextAndToolCallsInSameTurn(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{
			Role:    "assistant",
			Content: "Let me check...",
			ToolCalls: []moonshot.ToolCall{{
				ID:       "call_1",
				Type:     "function",
				Function: moonshot.ToolCallFunc{Name: "read_file", Arguments: `{"path":"cv.md"}`},
			}},
		},
		{Role: "assistant", Content: "Tu CV dice que eres SRE."},
	}}
	tools := &fakeTools{}
	var text strings.Builder

	history, err := Run(context.Background(),
		Deps{Model: model, Tools: tools, MaxTokens: 512, MaxToolRounds: 4},
		nil, "que dice mi cv?", func(e Event) error {
			if e.Kind == EventText {
				text.WriteString(e.Text)
			}
			return nil
		})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Both turns stream text; the first turn's narration must be part of it.
	if !strings.HasPrefix(text.String(), "Let me check...") {
		t.Errorf("streamed text = %q, want it to start with the first turn's narration", text.String())
	}
	if len(tools.calls) != 1 {
		t.Errorf("tool calls = %v, want the tool call to still run", tools.calls)
	}
	if history[len(history)-1].Content != "Tu CV dice que eres SRE." {
		t.Errorf("final history entry = %+v", history[len(history)-1])
	}
}

// TestRunAbortsPromptlyWhenEmitErrors guards the disconnected-browser path: a
// failing emit must stop the run immediately, without further model calls or
// tool executions.
func TestRunAbortsPromptlyWhenEmitErrors(t *testing.T) {
	disconnectErr := fmt.Errorf("client disconnected")
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", Content: "Hola, soy el agente."},
	}}
	tools := &fakeTools{}

	_, err := Run(context.Background(),
		Deps{Model: model, Tools: tools, MaxTokens: 512, MaxToolRounds: 4},
		nil, "hola", func(e Event) error {
			return disconnectErr
		})
	if err != disconnectErr {
		t.Fatalf("Run error = %v, want the emit error propagated", err)
	}
	if model.calls != 1 {
		t.Errorf("model called %d times, want exactly 1 (the failing call)", model.calls)
	}
	if len(tools.calls) != 0 {
		t.Errorf("tools called %v, want none after emit failed", tools.calls)
	}
}

// TestRunEmitsTruncationNoticeOnLengthFinish guards against silent
// truncation: a turn that hit max_tokens must tell the visitor, not just
// stop mid-word as if the agent had broken.
func TestRunEmitsTruncationNoticeOnLengthFinish(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", Content: "Si necesitas escalar en complejidad (múltiples autores, tax", FinishReason: "length"},
	}}
	var kinds []EventKind
	var noticeText string

	if _, err := Run(context.Background(),
		Deps{Model: model, Tools: &fakeTools{}, MaxTokens: 512, MaxToolRounds: 4},
		nil, "hola", func(e Event) error {
			kinds = append(kinds, e.Kind)
			if e.Kind == EventTruncated {
				noticeText = e.Text
			}
			return nil
		}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var count int
	for _, k := range kinds {
		if k == EventTruncated {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("EventTruncated emitted %d times, want 1: %v", count, kinds)
	}
	if noticeText == "" {
		t.Error("truncation notice text is empty")
	}
}

// TestRunNoTruncationNoticeOnNormalFinish guards against false positives: an
// answer that simply finished must not carry the truncation notice.
func TestRunNoTruncationNoticeOnNormalFinish(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", Content: "Hola, soy el agente.", FinishReason: "stop"},
	}}
	var kinds []EventKind

	if _, err := Run(context.Background(),
		Deps{Model: model, Tools: &fakeTools{}, MaxTokens: 512, MaxToolRounds: 4},
		nil, "hola", func(e Event) error {
			kinds = append(kinds, e.Kind)
			return nil
		}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, k := range kinds {
		if k == EventTruncated {
			t.Errorf("EventTruncated emitted for a normal stop: %v", kinds)
		}
	}
}

// TestRunNoTruncationNoticeOnToolCallPath guards against a false positive on
// the tool-call path: a turn that ends because the model requested a tool
// legitimately ends without being truncated, even if (adversarially, to
// exercise the branch) its finish_reason were "length".
func TestRunNoTruncationNoticeOnToolCallPath(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{
			Role:         "assistant",
			FinishReason: "length",
			ToolCalls: []moonshot.ToolCall{{
				ID:       "call_1",
				Type:     "function",
				Function: moonshot.ToolCallFunc{Name: "read_file", Arguments: `{"path":"cv.md"}`},
			}},
		},
		{Role: "assistant", Content: "Tu CV dice que eres SRE.", FinishReason: "stop"},
	}}
	var kinds []EventKind

	if _, err := Run(context.Background(),
		Deps{Model: model, Tools: &fakeTools{}, MaxTokens: 512, MaxToolRounds: 4},
		nil, "que dice mi cv?", func(e Event) error {
			kinds = append(kinds, e.Kind)
			return nil
		}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, k := range kinds {
		if k == EventTruncated {
			t.Errorf("EventTruncated emitted on the tool-call path: %v", kinds)
		}
	}
}

// TestRunReportsUsageSummedAcrossRounds guards the accounting hookup: OnUsage
// must see the total across every model call the turn made, not just the
// last one, and it must never be reachable from an Event (it is operational
// data, not something to send to the browser).
func TestRunReportsUsageSummedAcrossRounds(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", ToolCalls: []moonshot.ToolCall{{
			ID:       "call_1",
			Type:     "function",
			Function: moonshot.ToolCallFunc{Name: "read_file", Arguments: `{"path":"cv.md"}`},
		}}, Usage: &moonshot.Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, CachedTokens: 0}},
		{Role: "assistant", Content: "Tu CV dice que eres SRE.",
			Usage: &moonshot.Usage{PromptTokens: 150, CompletionTokens: 20, TotalTokens: 170, CachedTokens: 96}},
	}}
	var reported *moonshot.Usage
	var events []Event

	if _, err := Run(context.Background(),
		Deps{
			Model: model, Tools: &fakeTools{}, MaxTokens: 512, MaxToolRounds: 4,
			OnUsage: func(u moonshot.Usage) { reported = &u },
		},
		nil, "que dice mi cv?", func(e Event) error {
			events = append(events, e)
			return nil
		}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if reported == nil {
		t.Fatal("OnUsage was never called")
	}
	want := moonshot.Usage{PromptTokens: 250, CompletionTokens: 30, TotalTokens: 280, CachedTokens: 96}
	if *reported != want {
		t.Errorf("reported usage = %+v, want %+v (summed across both rounds)", *reported, want)
	}
	for _, e := range events {
		if strings.Contains(e.Text, "100") || strings.Contains(e.Text, "280") {
			t.Errorf("event %+v looks like it leaked a token count to the visitor", e)
		}
	}
}

// TestRunSkipsUsageReportWhenNoneAvailable guards against recording zeros as
// if they were real: a model that never reports usage must not trigger OnUsage.
func TestRunSkipsUsageReportWhenNoneAvailable(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{
		{Role: "assistant", Content: "Hola, soy el agente."},
	}}
	called := false

	if _, err := Run(context.Background(),
		Deps{
			Model: model, Tools: &fakeTools{}, MaxTokens: 512, MaxToolRounds: 4,
			OnUsage: func(moonshot.Usage) { called = true },
		},
		nil, "hola", func(Event) error { return nil }); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if called {
		t.Error("OnUsage was called even though the model reported no usage")
	}
}

func TestToolSchemasCoverAllThreeTools(t *testing.T) {
	names := map[string]bool{}
	for _, s := range ToolSchemas() {
		names[s.Function.Name] = true
		if s.Type != "function" {
			t.Errorf("schema %q has type %q, want function", s.Function.Name, s.Type)
		}
		if s.Function.Description == "" {
			t.Errorf("schema %q has no description", s.Function.Name)
		}
	}
	for _, want := range []string{"list_dir", "read_file", "search_content"} {
		if !names[want] {
			t.Errorf("ToolSchemas missing %q", want)
		}
	}
}

func TestRunStampsMessageWithOpenPage(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{{Role: "assistant", Content: "ok", FinishReason: "stop"}}}
	deps := Deps{Model: model, Tools: &fakeTools{}, MaxToolRounds: 3, Page: "2026/11/19/sir-evals-a-lot.md"}
	history := []moonshot.Message{
		{Role: "user", Content: "[page: 2026/12/27/same-model.md]\nwhat is this post about?"},
		{Role: "assistant", Content: "It is about the same-model check."},
	}
	got, err := Run(context.Background(), deps, history, "whats this page about", func(Event) error { return nil })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	sent := model.seen[0]
	if sent[0].Content != SystemPrompt {
		t.Errorf("the system prompt must not vary per page, so the prefix cache keeps working")
	}
	last := sent[len(sent)-1]
	if last.Role != "user" || last.Content != "[page: 2026/11/19/sir-evals-a-lot.md]\nwhats this page about" {
		t.Errorf("last message = %+v, want the new message stamped with the current page", last)
	}
	if got[0].Content != history[0].Content {
		t.Errorf("earlier turns must keep their own page stamp, got %q", got[0].Content)
	}
}

func TestRunLeavesMessageAloneWithoutPage(t *testing.T) {
	model := &fakeModel{turns: []*moonshot.Message{{Role: "assistant", Content: "ok", FinishReason: "stop"}}}
	deps := Deps{Model: model, Tools: &fakeTools{}, MaxToolRounds: 3}
	if _, err := Run(context.Background(), deps, nil, "hi", func(Event) error { return nil }); err != nil {
		t.Fatalf("Run: %v", err)
	}
	sent := model.seen[0]
	if got := sent[len(sent)-1].Content; got != "hi" {
		t.Errorf("message = %q, want it unchanged when no page is known", got)
	}
}
