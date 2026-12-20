package provider

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"pentagi/pkg/providers/pconfig"
	"pentagi/pkg/templates"

	"github.com/vxcontrol/langchaingo/llms"
	"github.com/vxcontrol/langchaingo/llms/streaming"
)

// catalogProvider embeds a nil Provider so an unstubbed method panics instead of answering zero values.
type catalogProvider struct {
	Provider

	model  string
	prefix string
	models pconfig.ModelsConfig
	config *pconfig.ProviderConfig
}

func (c *catalogProvider) Type() ProviderType                                 { return ProviderType("test") }
func (c *catalogProvider) Model(pconfig.ProviderOptionsType) string           { return c.model }
func (c *catalogProvider) ModelWithPrefix(pconfig.ProviderOptionsType) string { return c.prefix }
func (c *catalogProvider) GetModels() pconfig.ModelsConfig                    { return c.models }
func (c *catalogProvider) GetProviderConfig() *pconfig.ProviderConfig         { return c.config }
func (c *catalogProvider) GetPriceInfo(pconfig.ProviderOptionsType) *pconfig.PriceInfo {
	return nil
}
func (c *catalogProvider) GetUsage(map[string]any) pconfig.CallUsage { return pconfig.CallUsage{} }

func limit(value int) *int { return &value }

func catalogue() pconfig.ModelsConfig {
	return pconfig.ModelsConfig{
		{Name: "glm-5", ContextWindow: limit(204800), MaxOutputTokens: limit(131072)},
		{Name: "gpt-4o", ContextWindow: limit(128000), MaxOutputTokens: limit(16384)},
		{Name: "no-limits"},
	}
}

func appliedMaxTokens(t *testing.T, options []llms.CallOption) *int {
	t.Helper()

	var applied llms.CallOptions
	for _, option := range options {
		option(&applied)
	}

	return applied.MaxTokens
}

// toolCallIDModel answers one call at a time, as a model with one slot does, and ends the
// detection at answer cutAfter.
type toolCallIDModel struct {
	Provider

	kind     ProviderType
	ids      []string
	template string
	isProse  bool
	declared string
	cutAfter int
	cut      func()
	refusal  error

	isSilentAfterOne bool
	isSilent         bool

	mu       sync.Mutex
	answered int
}

func (m *toolCallIDModel) Type() ProviderType { return m.kind }

func (m *toolCallIDModel) Name() ProviderName { return ProviderName(m.kind) }

func (m *toolCallIDModel) GetToolCallIDTemplate(ctx context.Context, prompter templates.Prompter) (string, error) {
	return DetermineToolCallIDTemplate(ctx, m, pconfig.OptionsTypeSimple, prompter, m.declared)
}

func (m *toolCallIDModel) CallWithTools(
	ctx context.Context, _ pconfig.ProviderOptionsType, _ []llms.MessageContent, tools []llms.Tool, _ streaming.Callback,
) (*llms.ContentResponse, error) {
	m.mu.Lock()
	if m.isSilent || m.isSilentAfterOne && m.answered > 0 {
		m.mu.Unlock()
		<-ctx.Done()

		return nil, ctx.Err()
	}
	defer m.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.answered++
	if m.answered == m.cutAfter {
		m.cut()
	}
	if m.refusal != nil {
		return nil, m.refusal
	}

	name, args := tools[0].Function.Name, `{"value":7}`
	if name == patternFunctionName {
		args = fmt.Sprintf(`{"template":%q}`, m.template)
	}
	if m.isProse || name == patternFunctionName && m.template == "" {
		return &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: "I will not call it"}}}, nil
	}

	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{ToolCalls: []llms.ToolCall{{
		ID:           m.ids[(m.answered-1)%len(m.ids)],
		Type:         "function",
		FunctionCall: &llms.FunctionCall{Name: name, Arguments: args},
	}}}}}, nil
}

func (m *toolCallIDModel) answers() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.answered
}
