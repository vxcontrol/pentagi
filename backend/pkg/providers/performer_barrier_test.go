package providers

import (
	"context"
	"encoding/json"
	"testing"

	"pentagi/pkg/providers/pconfig"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/providers/tester/mock"
	"pentagi/pkg/templates"
	"pentagi/pkg/tools"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vxcontrol/langchaingo/llms"
	"github.com/vxcontrol/langchaingo/llms/streaming"
)

// batchModel returns the scripted batches in order and repeats the last one.
type batchModel struct {
	*mock.Provider

	batches [][]string
	calls   int
}

func (m *batchModel) CallWithTools(
	context.Context, pconfig.ProviderOptionsType, []llms.MessageContent, []llms.Tool, streaming.Callback,
) (*llms.ContentResponse, error) {
	batch := m.batches[min(m.calls, len(m.batches)-1)]
	m.calls++

	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{ToolCalls: batchCalls(m.calls, batch)}}}, nil
}

// batchCalls gives every call its own arguments, so the repeat detector stays out of the way.
func batchCalls(turn int, names []string) []llms.ToolCall {
	calls := make([]llms.ToolCall, 0, len(names))
	for i, name := range names {
		id, _ := json.Marshal(map[string]int{"turn": turn, "call": i})
		calls = append(calls, llms.ToolCall{
			ID: name + string(id), Type: "function",
			FunctionCall: &llms.FunctionCall{Name: name, Arguments: string(id)},
		})
	}

	return calls
}

// batchExecutor records what ran; "done" is its barrier. onExecute runs inside every call.
type batchExecutor struct {
	tools.ContextToolsExecutor

	ran       []string
	onExecute func()
}

func (e *batchExecutor) Tools() []llms.Tool {
	return []llms.Tool{
		{Type: "function", Function: &llms.FunctionDefinition{Name: "terminal"}},
		{Type: "function", Function: &llms.FunctionDefinition{Name: "done"}},
	}
}

func (e *batchExecutor) IsBarrierFunction(name string) bool    { return name == "done" }
func (e *batchExecutor) IsFunctionExists(string) bool          { return false }
func (e *batchExecutor) GetBarrierToolNames() []string         { return []string{"done"} }
func (e *batchExecutor) GetBarrierTools() []tools.FunctionInfo { return nil }

func (e *batchExecutor) Execute(
	_ context.Context, _ int64, _, name, _, _ string, _ json.RawMessage,
) (string, error) {
	e.ran = append(e.ran, name)
	if e.onExecute != nil {
		e.onExecute()
	}

	return "ok", nil
}

func newBatchFlow(batches ...[]string) (*flowProvider, *batchModel, *performerStopQuerier) {
	model := &batchModel{
		Provider: mock.NewProvider(provider.ProviderOpenAI, "openai", "gpt-5.6-sol"),
		batches:  batches,
	}
	db := &performerStopQuerier{}
	fp := newFlowProvider()
	fp.db = db
	fp.Provider = model
	fp.prompter = templates.NewDefaultPrompter()

	return fp, model, db
}

func storedToolResponses(t *testing.T, db *performerStopQuerier) map[string]string {
	t.Helper()
	require.NotEmpty(t, db.chains)
	var chain []llms.MessageContent
	require.NoError(t, json.Unmarshal([]byte(db.chains[len(db.chains)-1]), &chain))

	answers := map[string]string{}
	for _, msg := range chain {
		for _, part := range msg.Parts {
			if response, ok := part.(llms.ToolCallResponse); ok {
				answers[response.ToolCallID] = response.Content
			}
		}
	}

	return answers
}

func TestPerformer_PerformAgentChain_RunsNothingAfterABarrierInTheSameBatch(t *testing.T) {
	fp, model, db := newBatchFlow([]string{"terminal", "done", "terminal", "done"})
	executor := &batchExecutor{}

	err := fp.performAgentChain(context.Background(), pconfig.OptionsTypePentester, 1, nil, nil, nil, executor, nil)

	require.NoError(t, err)
	assert.Equal(t, 1, model.calls)
	assert.Equal(t, []string{"terminal", "done"}, executor.ran)

	answers := storedToolResponses(t, db)
	require.Len(t, answers, 4, "every call of the batch needs an answer for the chain to be resumable")
	calls := batchCalls(1, []string{"terminal", "done", "terminal", "done"})
	assert.Equal(t, "ok", answers[calls[1].ID])
	assert.Contains(t, answers[calls[2].ID], "did not run")
	assert.Contains(t, answers[calls[3].ID], "did not run")
}

func TestPerformer_PerformAgentChain_RunsNothingAfterAStopInTheSameBatch(t *testing.T) {
	fp, _, _ := newBatchFlow([]string{"terminal", "terminal"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	executor := &batchExecutor{onExecute: cancel}

	err := fp.performAgentChain(ctx, pconfig.OptionsTypePentester, 1, nil, nil, nil, executor, nil)

	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"terminal"}, executor.ran)
}
