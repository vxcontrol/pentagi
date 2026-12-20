package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pentagi/pkg/config"
	"pentagi/pkg/providers/custom"
	"pentagi/pkg/providers/deepseek"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/providers/tester/mock"
	"pentagi/pkg/templates"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProvider_SetProvider_SwitchesOnlyWhenTheNameOrConfigurationChanges(t *testing.T) {
	withConfig := func(prv *mock.Provider, raw string) *mock.Provider {
		prv.SetRawConfig([]byte(raw))
		return prv
	}

	tests := []struct {
		name         string
		current      provider.Provider
		incoming     provider.Provider
		wantSwitch   bool
		wantTemplate string
		wantErr      string
	}{
		{
			name:         "the same name and configuration keeps the installed provider",
			current:      mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model"),
			incoming:     mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model"),
			wantTemplate: "call_{r:24:b}",
		},
		{
			name:         "the same name with another configuration switches",
			current:      withConfig(mock.NewProvider(provider.ProviderOpenAI, "openai", "gpt-x"), `{"base_url":"https://gateway.internal"}`),
			incoming:     withConfig(mock.NewProvider(provider.ProviderOpenAI, "openai", "gpt-x"), `{"base_url":"https://api.openai.com"}`),
			wantSwitch:   true,
			wantTemplate: "toolu_{r:24:b}",
		},
		{
			name:         "another name switches",
			current:      mock.NewProvider(provider.ProviderQwen, "my-qwen", "qwen-model"),
			incoming:     mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model"),
			wantSwitch:   true,
			wantTemplate: "toolu_{r:24:b}",
		},
		{
			name:         "a provider that resolves no template gets the default one",
			current:      mock.NewProvider(provider.ProviderQwen, "my-qwen", "qwen-model"),
			incoming:     &providerTemplateStub{Provider: mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model")},
			wantSwitch:   true,
			wantTemplate: "call_{r:24:x}",
		},
		{
			name:    "a provider whose ids show no pattern takes the template it declares",
			current: mock.NewProvider(provider.ProviderQwen, "my-qwen", "qwen-model"),
			incoming: &providerTemplateStub{
				Provider: mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model"),
				template: "declared_{r:8:x}",
				err:      provider.ErrToolCallIDSamplesAlike,
			},
			wantSwitch:   true,
			wantTemplate: "declared_{r:8:x}",
		},
		{
			name:    "a template that cannot be resolved is refused",
			current: mock.NewProvider(provider.ProviderQwen, "my-qwen", "qwen-model"),
			incoming: &providerTemplateStub{
				Provider: mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model"),
				err:      errors.New("model unreachable"),
			},
			wantErr: "failed to get tool call ID template: model unreachable",
		},
		{
			name:    "no provider is refused",
			current: mock.NewProvider(provider.ProviderQwen, "qwen", "qwen-model"),
			wantErr: "new provider is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fp := &flowProvider{mx: &sync.RWMutex{}, tcIDTemplate: "call_{r:24:b}", Provider: tt.current}

			changed, template, err := fp.SetProvider(context.Background(), tt.incoming)

			installed, stored := tt.current, "call_{r:24:b}"
			if tt.wantSwitch {
				installed, stored = tt.incoming, tt.wantTemplate
			}
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantSwitch, changed)
			assert.Equal(t, tt.wantTemplate, template, "the reported template")
			assert.Same(t, installed, fp.Provider, "the installed provider")
			assert.Equal(t, stored, fp.ToolCallIDTemplate(), "the stored template")
		})
	}
}

func TestProvider_SetProvider_LeavesTheRequestTimeToWriteTheSwitch(t *testing.T) {
	assert.Less(t, switchCallsTimeout, 30*time.Second, "the operation of a message has 30 s")
}

func TestProvider_SetProvider_RefusesAModelThatAnsweredWithoutAToolCallBeforeItsBound(t *testing.T) {
	bound := switchCallsTimeout
	t.Cleanup(func() { switchCallsTimeout = bound })
	switchCallsTimeout = time.Second

	inWords := func(w http.ResponseWriter) {
		fmt.Fprint(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,`+
			`"message":{"role":"assistant","content":"I will not call it"},"finish_reason":"stop"}]}`)
	}
	refused := func(text string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, text)
		}
	}
	customDoor := func(t *testing.T, url string) provider.Provider {
		cfg := &config.Config{LLMServerKey: "key", LLMServerURL: url, LLMServerModel: "m"}
		pcfg, err := custom.DefaultProviderConfig(cfg)
		require.NoError(t, err)
		door, err := custom.New(cfg, "custom", pcfg, nil)
		require.NoError(t, err)

		return door
	}
	declaringDoor := func(t *testing.T, url string) provider.Provider {
		cfg := &config.Config{DeepSeekAPIKey: "key", DeepSeekServerURL: url}
		pcfg, err := deepseek.DefaultProviderConfig()
		require.NoError(t, err)
		door, err := deepseek.New(cfg, "deepseek", pcfg)
		require.NoError(t, err)

		return door
	}

	for _, tc := range []struct {
		name       string
		door       func(t *testing.T, url string) provider.Provider
		answer     func(http.ResponseWriter)
		wantSwitch bool
	}{
		{name: "words", door: customDoor, answer: inWords},
		{name: "a refusal as Ollama words it", door: customDoor, answer: refused("m:latest does not support tools")},
		{name: "a refusal in other words", door: customDoor, answer: refused("m does not support Function Calling")},
		{name: "words to the declared template", door: declaringDoor, answer: inWords},
		{name: "a refusal to the declared template", door: declaringDoor, answer: refused("m does not support tools")},
		{name: "no answer", door: customDoor, wantSwitch: true},
		{name: "no answer to the declared template", door: declaringDoor, wantSwitch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var isAnswered atomic.Bool
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The server sees a caller leave only once the body is read.
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/models") {
					fmt.Fprint(w, `{"object":"list","data":[]}`)
					return
				}
				if tc.answer == nil || !isAnswered.CompareAndSwap(false, true) {
					<-r.Context().Done()
					return
				}
				tc.answer(w)
			}))
			defer model.Close()

			current := mock.NewProvider(provider.ProviderQwen, "my-qwen", "qwen-model")
			fp := &flowProvider{
				mx:           &sync.RWMutex{},
				tcIDTemplate: "call_{r:24:b}",
				Provider:     current,
				prompter:     templates.NewDefaultPrompter(),
			}
			incoming := tc.door(t, model.URL)
			ctx, cancel := context.WithTimeout(provider.WithoutToolCallIDTemplateCache(context.Background()), 30*time.Second)
			defer cancel()

			changed, _, err := fp.SetProvider(ctx, incoming)

			assert.Equal(t, tc.wantSwitch, changed)
			if tc.wantSwitch {
				require.NoError(t, err)
				assert.Same(t, incoming, fp.Provider)

				return
			}
			require.ErrorIs(t, err, provider.ErrModelAnsweredWithoutToolCall)
			assert.Same(t, current, fp.Provider)
			assert.Equal(t, "call_{r:24:b}", fp.ToolCallIDTemplate())
		})
	}
}

func TestProvider_SetProvider_TakesTheDeclaredTemplateWhenItsBoundCutsTheDetection(t *testing.T) {
	bound := switchCallsTimeout
	t.Cleanup(func() { switchCallsTimeout = bound })

	tests := []struct {
		name       string
		bound      time.Duration
		caller     func(t *testing.T) context.Context
		answer     error
		wantSwitch bool
		wantErr    string
	}{
		{
			name:  "the bound ends first and the caller keeps the time left",
			bound: 50 * time.Millisecond,
			caller: func(t *testing.T) context.Context {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				t.Cleanup(cancel)
				return ctx
			},
			wantSwitch: true,
		},
		{
			name:  "the bound ends after the model answered without a tool call",
			bound: 50 * time.Millisecond,
			caller: func(t *testing.T) context.Context {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				t.Cleanup(cancel)
				return ctx
			},
			answer:  fmt.Errorf("%w: refused", provider.ErrModelAnsweredWithoutToolCall),
			wantErr: "failed to get tool call ID template: the model answered the detection without a tool call: refused",
		},
		{
			name:  "the deadline of the caller ends first",
			bound: time.Minute,
			caller: func(t *testing.T) context.Context {
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				t.Cleanup(cancel)
				return ctx
			},
			wantErr: "failed to get tool call ID template: context deadline exceeded",
		},
		{
			name:  "the caller went away",
			bound: time.Minute,
			caller: func(t *testing.T) context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			wantErr: "failed to get tool call ID template: context canceled",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			switchCallsTimeout = tt.bound
			current := mock.NewProvider(provider.ProviderQwen, "my-qwen", "qwen-model")
			incoming := &providerTemplateStub{
				Provider: mock.NewProvider(provider.ProviderCustom, "custom", "slow-model"),
				template: "declared_{r:8:x}",
				hangs:    true,
				err:      tt.answer,
			}
			fp := &flowProvider{mx: &sync.RWMutex{}, tcIDTemplate: "call_{r:24:b}", Provider: current}
			ctx := tt.caller(t)

			changed, template, err := fp.SetProvider(ctx, incoming)

			assert.Equal(t, tt.wantSwitch, changed)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Same(t, current, fp.Provider, "the installed provider")
				assert.Equal(t, "call_{r:24:b}", fp.ToolCallIDTemplate(), "the stored template")
				return
			}
			require.NoError(t, err)
			require.NoError(t, ctx.Err(), "the caller still has to write the switch")
			assert.Equal(t, "declared_{r:8:x}", template, "the reported template")
			assert.Same(t, incoming, fp.Provider, "the installed provider")
			assert.Equal(t, "declared_{r:8:x}", fp.ToolCallIDTemplate(), "the stored template")
		})
	}
}

func TestProvider_GetTaskTitle_TakesTheTitleFromTheInputWhenTheModelDoesNotAnswer(t *testing.T) {
	refused := errors.New("API returned unexpected status code: 400: the request was rejected")
	prv := mock.NewProvider(provider.ProviderMistral, "mistral", "ministral-8b")
	prv.SetResponses([]mock.ResponseConfig{{Key: "Task Title Generator", Response: refused}})

	fp := newFlowProvider()
	fp.Provider = prv
	fp.prompter = templates.NewDefaultPrompter()

	got, err := fp.GetTaskTitle(t.Context(), "Enumerate the SMB shares on 10.0.0.5\nand report anonymous access")

	require.NoError(t, err, "a task starts whether or not the model names it")
	assert.Equal(t, "Enumerate the SMB shares on 10.0.0.5", got)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = fp.GetTaskTitle(ctx, "Enumerate the SMB shares on 10.0.0.5")
	require.Error(t, err, "a task its caller abandoned is not named from defaults")
}
