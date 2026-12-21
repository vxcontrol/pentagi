package providers

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"pentagi/pkg/config"
	"pentagi/pkg/csum"
	"pentagi/pkg/database"
	"pentagi/pkg/docker"
	"pentagi/pkg/graphiti"
	obs "pentagi/pkg/observability"
	"pentagi/pkg/observability/langfuse"
	"pentagi/pkg/providers/anthropic"
	"pentagi/pkg/providers/embeddings"
	"pentagi/pkg/providers/pconfig"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/providers/tester"
	"pentagi/pkg/templates"
	"pentagi/pkg/tools"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/sirupsen/logrus"
)

const deltaCallCounter = 10000

const defaultTestParallelWorkersNumber = 16

const summarizerCacheMaxSize = 100

// newSummarizerCache creates a fixed-size LRU cache for summarizer results.
// Using lru.Cache (non-expirable) instead of expirable.LRU avoids spawning a
// per-instance background goroutine that would otherwise accumulate for every
// short-lived flow/assistant provider.
func newSummarizerCache() *lru.Cache[[32]byte, string] {
	c, _ := lru.New[[32]byte, string](summarizerCacheMaxSize)
	return c
}

const pentestDockerImage = "vxcontrol/kali-linux"

type ProviderController interface {
	NewFlowProvider(
		ctx context.Context,
		prvname provider.ProviderName,
		prompter templates.Prompter,
		executor tools.FlowToolsExecutor,
		flowID, userID int64,
		askUser bool,
		input string,
	) (FlowProvider, error)
	LoadFlowProvider(
		ctx context.Context,
		prvname provider.ProviderName,
		prompter templates.Prompter,
		executor tools.FlowToolsExecutor,
		flowID, userID int64,
		askUser bool,
		image, language, title, tcIDTemplate string,
	) (FlowProvider, error)
	// NewAssistantProvider falls back to flowTemplate when the detection of the tool call id
	// template fails; it must come from a flow on the same provider.
	NewAssistantProvider(
		ctx context.Context,
		prvname provider.ProviderName,
		prompter templates.Prompter,
		executor tools.FlowToolsExecutor,
		assistantID, flowID, userID int64,
		image, input, flowTemplate string,
		streamCb StreamMessageHandler,
	) (AssistantProvider, error)
	LoadAssistantProvider(
		ctx context.Context,
		prvname provider.ProviderName,
		prompter templates.Prompter,
		executor tools.FlowToolsExecutor,
		assistantID, flowID, userID int64,
		image, language, title, tcIDTemplate string,
		streamCb StreamMessageHandler,
	) (AssistantProvider, error)

	Embedder() embeddings.Embedder
	GraphitiClient() *graphiti.Client
	DefaultProviders() provider.Providers
	DefaultProvidersConfig() provider.ProvidersConfig
	GetProvider(
		ctx context.Context,
		prvname provider.ProviderName,
		userID int64,
	) (provider.Provider, error)
	GetProviders(
		ctx context.Context,
		userID int64,
	) (provider.Providers, error)

	NewProvider(prv database.Provider) (provider.Provider, error)
	CreateProvider(
		ctx context.Context,
		userID int64,
		prvname provider.ProviderName,
		prvtype provider.ProviderType,
		config *pconfig.ProviderConfig,
	) (database.Provider, error)
	UpdateProvider(
		ctx context.Context,
		userID int64,
		prvID int64,
		prvname provider.ProviderName,
		config *pconfig.ProviderConfig,
	) (database.Provider, error)
	DeleteProvider(
		ctx context.Context,
		userID int64,
		prvID int64,
	) (database.Provider, error)

	SeedDefaultProviders(ctx context.Context, userID int64) error

	TestAgent(
		ctx context.Context,
		prvtype provider.ProviderType,
		agentType pconfig.ProviderOptionsType,
		config *pconfig.AgentConfig,
		simple *pconfig.AgentConfig,
	) (tester.AgentTestResults, error)
	TestProvider(
		ctx context.Context,
		prvtype provider.ProviderType,
		config *pconfig.ProviderConfig,
	) (tester.ProviderTestResults, error)
}

type providerController struct {
	db             database.Querier
	cfg            *config.Config
	docker         docker.DockerClient
	embedder       embeddings.Embedder
	graphitiClient *graphiti.Client

	startCallNumber *atomic.Int64

	summarizerAgent     csum.Summarizer
	summarizerAssistant csum.Summarizer

	defaultConfigs provider.ProvidersConfig

	// defaultConfigErrors records, per provider type, why buildDefaultConfigs
	// tolerated a load failure (type disabled + unreadable custom config path).
	// patchProviderConfig surfaces this instead of a bare "not found" so a later
	// CreateProvider/UpdateProvider attempt on that type reports the real root
	// cause (e.g. a bad BEDROCK_CONFIG_PATH) rather than an ambiguous message
	// that reads the same as "this provider type does not exist at all".
	defaultConfigErrors map[provider.ProviderType]error

	provider.Providers
}

func buildDefaultConfigs(
	cfg *config.Config,
) (provider.ProvidersConfig, map[provider.ProviderType]error, error) {
	defaultConfigs := make(provider.ProvidersConfig)
	skipReasons := make(map[provider.ProviderType]error)
	for _, e := range providerRegistry {
		config, err := e.NewConfig(cfg)
		if err != nil {
			// A returned error here aborts startup; tolerate it for disabled providers.
			if !e.Enabled(cfg) {
				logrus.WithError(err).Warnf("skipping config for disabled %s provider", e.Type)
				skipReasons[e.Type] = err
				continue
			}
			return nil, nil, fmt.Errorf("failed to create %s provider config: %w", e.Type, err)
		}
		defaultConfigs[e.Type] = config
	}
	return defaultConfigs, skipReasons, nil
}

func NewProviderController(
	cfg *config.Config,
	db database.Querier,
	docker docker.DockerClient,
) (ProviderController, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is required")
	}

	embedder, err := embeddings.New(cfg)
	if err != nil {
		logrus.WithError(err).Errorf("failed to create embedder '%s'", cfg.EmbeddingProvider)
	}

	providers := make(provider.Providers)

	defaultConfigs, defaultConfigErrors, err := buildDefaultConfigs(cfg)
	if err != nil {
		return nil, err
	}

	if cfg.LLMServerURL != "" && cfg.LLMServerKey == "" {
		logrus.Warn("custom provider disabled: LLM_SERVER_URL is set but LLM_SERVER_KEY is empty")
	}

	if notice := anthropic.CredentialsNotice(cfg); notice != "" {
		logrus.Warn(notice)
	}

	for _, e := range providerRegistry {
		if !e.Enabled(cfg) {
			continue
		}

		p, err := e.New(cfg, e.Name, defaultConfigs[e.Type])
		if err != nil {
			return nil, fmt.Errorf("failed to create %s provider: %w", e.Type, err)
		}

		providers[e.Name] = p
	}

	summarizerAgent := csum.NewSummarizer(csum.SummarizerConfig{
		PreserveLast:   cfg.SummarizerPreserveLast,
		UseQA:          cfg.SummarizerUseQA,
		SummHumanInQA:  cfg.SummarizerSumHumanInQA,
		LastSecBytes:   cfg.SummarizerLastSecBytes,
		MaxBPBytes:     cfg.SummarizerMaxBPBytes,
		MaxQASections:  cfg.SummarizerMaxQASections,
		MaxQABytes:     cfg.SummarizerMaxQABytes,
		KeepQASections: cfg.SummarizerKeepQASections,
	})

	summarizerAssistant := csum.NewSummarizer(csum.SummarizerConfig{
		PreserveLast:   cfg.AssistantSummarizerPreserveLast,
		UseQA:          true,
		SummHumanInQA:  false,
		LastSecBytes:   cfg.AssistantSummarizerLastSecBytes,
		MaxBPBytes:     cfg.AssistantSummarizerMaxBPBytes,
		MaxQASections:  cfg.AssistantSummarizerMaxQASections,
		MaxQABytes:     cfg.AssistantSummarizerMaxQABytes,
		KeepQASections: cfg.AssistantSummarizerKeepQASections,
	})

	graphitiClient, err := graphiti.NewClient(
		cfg.GraphitiURL,
		time.Duration(cfg.GraphitiTimeout)*time.Second,
		cfg.GraphitiEnabled && cfg.GraphitiURL != "",
	)
	if err != nil {
		logrus.WithError(err).Warn("failed to initialize graphiti client, continuing without it")
		graphitiClient = &graphiti.Client{}
	}

	pc := &providerController{
		db:             db,
		cfg:            cfg,
		docker:         docker,
		embedder:       embedder,
		graphitiClient: graphitiClient,

		startCallNumber: newAtomicInt64(0), // 0 means to make it random

		summarizerAgent:     summarizerAgent,
		summarizerAssistant: summarizerAssistant,

		defaultConfigs:      defaultConfigs,
		defaultConfigErrors: defaultConfigErrors,

		Providers: providers,
	}

	// Seed configured system providers into the DB for all existing users so
	// they are immediately available without any UI interaction. This runs on
	// every startup, so editing a YAML config file and restarting PentAGI
	// automatically propagates new values.
	ctx := context.Background()
	if users, err := db.GetUsers(ctx); err != nil {
		logrus.WithError(err).Warn("failed to fetch users for provider seeding")
	} else {
		for _, u := range users {
			if err := pc.SeedDefaultProviders(ctx, u.ID); err != nil {
				logrus.WithError(err).Warnf("failed to seed default providers for user %d", u.ID)
			}
		}
	}

	return pc, nil
}

func (pc *providerController) NewFlowProvider(
	ctx context.Context,
	prvname provider.ProviderName,
	prompter templates.Prompter,
	executor tools.FlowToolsExecutor,
	flowID, userID int64,
	askUser bool,
	input string,
) (FlowProvider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.NewFlowProvider")
	defer span.End()

	prv, err := pc.GetProvider(ctx, prvname, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get provider: %w", err)
	}

	image, err := pc.setupImage(ctx, prv, prompter, flowID, input)
	if err != nil {
		return nil, err
	}

	language, err := setupLanguage(ctx, prv, prompter, flowID, input)
	if err != nil {
		return nil, err
	}

	title, err := setupTitle(ctx, prv, prompter, flowID, input, language)
	if err != nil {
		return nil, err
	}

	tcIDTemplate, err := setupToolCallIDTemplate(ctx, prv, prompter, flowID, "")
	if err != nil {
		return nil, err
	}

	fp := &flowProvider{
		db:              pc.db,
		mx:              &sync.RWMutex{},
		cfg:             pc.cfg,
		embedder:        pc.embedder,
		graphitiClient:  pc.graphitiClient,
		flowID:          flowID,
		callCounter:     newAtomicInt64(pc.startCallNumber.Add(deltaCallCounter)),
		image:           image,
		title:           title,
		language:        language,
		askUser:         askUser,
		planning:        pc.cfg.AgentPlanningStepEnabled,
		tcIDTemplate:    toolCallIDTemplateOrDefault(tcIDTemplate),
		prompter:        prompter,
		executor:        executor,
		summarizer:      pc.summarizerAgent,
		summarizerCache: newSummarizerCache(),
		Provider:        prv,
		maxGACallsLimit: pc.cfg.MaxGeneralAgentToolCalls,
		maxLACallsLimit: pc.cfg.MaxLimitedAgentToolCalls,
		buildMonitor: func() *executionMonitor {
			return &executionMonitor{
				enabled:        pc.cfg.ExecutionMonitorEnabled,
				sameThreshold:  pc.cfg.ExecutionMonitorSameToolLimit,
				totalThreshold: pc.cfg.ExecutionMonitorTotalToolLimit,
			}
		},
	}

	return fp, nil
}

func (pc *providerController) LoadFlowProvider(
	ctx context.Context,
	prvname provider.ProviderName,
	prompter templates.Prompter,
	executor tools.FlowToolsExecutor,
	flowID, userID int64,
	askUser bool,
	image, language, title, tcIDTemplate string,
) (FlowProvider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.LoadFlowProvider")
	defer span.End()

	prv, err := pc.GetProvider(ctx, prvname, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get provider: %w", err)
	}

	fp := &flowProvider{
		db:              pc.db,
		mx:              &sync.RWMutex{},
		cfg:             pc.cfg,
		embedder:        pc.embedder,
		graphitiClient:  pc.graphitiClient,
		flowID:          flowID,
		callCounter:     newAtomicInt64(pc.startCallNumber.Add(deltaCallCounter)),
		image:           image,
		title:           title,
		language:        language,
		askUser:         askUser,
		planning:        pc.cfg.AgentPlanningStepEnabled,
		tcIDTemplate:    toolCallIDTemplateOrDefault(tcIDTemplate),
		prompter:        prompter,
		executor:        executor,
		summarizer:      pc.summarizerAgent,
		summarizerCache: newSummarizerCache(),
		Provider:        prv,
		maxGACallsLimit: pc.cfg.MaxGeneralAgentToolCalls,
		maxLACallsLimit: pc.cfg.MaxLimitedAgentToolCalls,
		buildMonitor: func() *executionMonitor {
			return &executionMonitor{
				enabled:        pc.cfg.ExecutionMonitorEnabled,
				sameThreshold:  pc.cfg.ExecutionMonitorSameToolLimit,
				totalThreshold: pc.cfg.ExecutionMonitorTotalToolLimit,
			}
		},
	}

	return fp, nil
}

func (pc *providerController) Embedder() embeddings.Embedder {
	return pc.embedder
}

func (pc *providerController) GraphitiClient() *graphiti.Client {
	return pc.graphitiClient
}

func (pc *providerController) NewAssistantProvider(
	ctx context.Context,
	prvname provider.ProviderName,
	prompter templates.Prompter,
	executor tools.FlowToolsExecutor,
	assistantID, flowID, userID int64,
	image, input, flowTemplate string,
	streamCb StreamMessageHandler,
) (AssistantProvider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.NewAssistantProvider")
	defer span.End()

	prv, err := pc.GetProvider(ctx, prvname, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get provider: %w", err)
	}

	language, err := setupLanguage(ctx, prv, prompter, flowID, input)
	if err != nil {
		return nil, err
	}

	title, err := setupTitle(ctx, prv, prompter, flowID, input, language)
	if err != nil {
		return nil, err
	}

	tcIDTemplate, err := setupToolCallIDTemplate(ctx, prv, prompter, flowID, flowTemplate)
	if err != nil {
		return nil, err
	}

	ap := &assistantProvider{
		id:         assistantID,
		summarizer: pc.summarizerAssistant,
		fp: flowProvider{
			db:              pc.db,
			mx:              &sync.RWMutex{},
			cfg:             pc.cfg,
			embedder:        pc.embedder,
			graphitiClient:  pc.graphitiClient,
			flowID:          flowID,
			callCounter:     newAtomicInt64(pc.startCallNumber.Add(deltaCallCounter)),
			image:           image,
			title:           title,
			language:        language,
			tcIDTemplate:    toolCallIDTemplateOrDefault(tcIDTemplate),
			prompter:        prompter,
			executor:        executor,
			streamCb:        streamCb,
			summarizer:      pc.summarizerAgent,
			summarizerCache: newSummarizerCache(),
			Provider:        prv,
			maxGACallsLimit: pc.cfg.MaxGeneralAgentToolCalls,
			maxLACallsLimit: pc.cfg.MaxLimitedAgentToolCalls,
			buildMonitor: func() *executionMonitor {
				return &executionMonitor{
					enabled:        pc.cfg.ExecutionMonitorEnabled,
					sameThreshold:  pc.cfg.ExecutionMonitorSameToolLimit,
					totalThreshold: pc.cfg.ExecutionMonitorTotalToolLimit,
				}
			},
		},
	}

	return ap, nil
}

func (pc *providerController) LoadAssistantProvider(
	ctx context.Context,
	prvname provider.ProviderName,
	prompter templates.Prompter,
	executor tools.FlowToolsExecutor,
	assistantID, flowID, userID int64,
	image, language, title, tcIDTemplate string,
	streamCb StreamMessageHandler,
) (AssistantProvider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.LoadAssistantProvider")
	defer span.End()

	prv, err := pc.GetProvider(ctx, prvname, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get provider: %w", err)
	}

	ap := &assistantProvider{
		id:         assistantID,
		summarizer: pc.summarizerAssistant,
		fp: flowProvider{
			db:              pc.db,
			mx:              &sync.RWMutex{},
			cfg:             pc.cfg,
			embedder:        pc.embedder,
			graphitiClient:  pc.graphitiClient,
			flowID:          flowID,
			callCounter:     newAtomicInt64(pc.startCallNumber.Add(deltaCallCounter)),
			image:           image,
			title:           title,
			language:        language,
			tcIDTemplate:    toolCallIDTemplateOrDefault(tcIDTemplate),
			prompter:        prompter,
			executor:        executor,
			streamCb:        streamCb,
			summarizer:      pc.summarizerAgent,
			summarizerCache: newSummarizerCache(),
			Provider:        prv,
			maxGACallsLimit: pc.cfg.MaxGeneralAgentToolCalls,
			maxLACallsLimit: pc.cfg.MaxLimitedAgentToolCalls,
			buildMonitor: func() *executionMonitor {
				return &executionMonitor{
					enabled:        pc.cfg.ExecutionMonitorEnabled,
					sameThreshold:  pc.cfg.ExecutionMonitorSameToolLimit,
					totalThreshold: pc.cfg.ExecutionMonitorTotalToolLimit,
				}
			},
		},
	}

	return ap, nil
}

func (pc *providerController) DefaultProviders() provider.Providers {
	return pc.Providers
}

func (pc *providerController) DefaultProvidersConfig() provider.ProvidersConfig {
	return pc.defaultConfigs
}

func (pc *providerController) GetProvider(
	ctx context.Context,
	prvname provider.ProviderName,
	userID int64,
) (provider.Provider, error) {
	prv, err := pc.resolveProvider(ctx, prvname, userID)
	if err != nil {
		return nil, err
	}

	return pc.withFallback(ctx, prv, userID), nil
}

func (pc *providerController) withFallback(
	ctx context.Context,
	primary provider.Provider,
	userID int64,
) provider.Provider {
	name := provider.ProviderName(strings.TrimSpace(pc.cfg.LLMFallbackProvider))
	if name == "" || name == primary.Name() {
		return primary
	}

	backup, err := pc.resolveProvider(ctx, name, userID)
	if err != nil {
		logrus.WithContext(ctx).WithError(err).
			Warnf("fallback provider '%s' does not resolve, calls will not switch", name)
		return primary
	}

	return provider.WithFailover(primary, backup, func(
		ctx context.Context, from, to provider.ProviderName, callErr error,
	) {
		logrus.WithContext(ctx).WithError(callErr).WithFields(logrus.Fields{
			"from": from,
			"to":   to,
		}).Warn("provider call failed, repeating it on the fallback provider")

		_, observation := obs.Observer.NewObservation(ctx)
		observation.Event(
			langfuse.WithEventName("provider failover"),
			langfuse.WithEventInput(map[string]any{
				"from": string(from),
				"to":   string(to),
			}),
			langfuse.WithEventMetadata(langfuse.Metadata{
				"from":    string(from),
				"to":      string(to),
				"user_id": userID,
			}),
			langfuse.WithEventLevel(langfuse.ObservationLevelWarning),
			langfuse.WithEventStatus(callErr.Error()),
		)
	})
}

func (pc *providerController) resolveProvider(
	ctx context.Context,
	prvname provider.ProviderName,
	userID int64,
) (provider.Provider, error) {
	// Lookup user defined providers first so they take precedence over built-in providers
	prv, err := pc.db.GetUserProviderByName(ctx, database.GetUserProviderByNameParams{
		Name:   string(prvname),
		UserID: userID,
	})
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("failed to get provider '%s' from database: %w", prvname, err)
	}
	if err == nil {
		return pc.NewProvider(prv)
	}

	// Fall back to built-in default providers
	return pc.Get(prvname)
}

func (pc *providerController) GetProviders(
	ctx context.Context,
	userID int64,
) (provider.Providers, error) {
	providersMap := make(provider.Providers, len(pc.Providers))

	// Copy default providers
	for prvname, prv := range pc.Providers {
		providersMap[prvname] = prv
	}

	// Copy user providers
	providers, err := pc.db.GetUserProviders(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user providers: %w", err)
	}

	for _, prv := range providers {
		p, err := pc.NewProvider(prv)
		if err != nil {
			// Any unbuildable saved provider (its type is disabled, or its stored
			// config is stale/invalid) is skipped, not propagated — one bad row must
			// not take down the whole list. Logged at Warn (not Error) since this is
			// an expected, recoverable condition (e.g. a type disabled via env vars),
			// but it must stay visible in production logs rather than silently
			// disappearing the provider from the list on every fetch.
			logrus.WithError(err).Warnf("skipping unusable user provider '%s' (type '%s')", prv.Name, prv.Type)
			continue
		}
		providersMap[provider.ProviderName(prv.Name)] = p
	}

	return providersMap, nil
}

func (pc *providerController) NewProvider(prv database.Provider) (provider.Provider, error) {
	if len(prv.Config) == 0 {
		prv.Config = []byte(pconfig.EmptyProviderConfigRaw)
	}

	// Check if the provider type is available via check default one
	providerName := provider.ProviderName(prv.Name)
	providerType := provider.ProviderType(prv.Type)
	if !pc.ListTypes().Contains(providerType) {
		return nil, fmt.Errorf("provider type '%s' is not available", prv.Type)
	}

	e, ok := entryForType(providerType)
	if !ok {
		return nil, fmt.Errorf("unknown provider type: %s", prv.Type)
	}

	config, err := e.BuildConfig(pc.cfg, prv.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to build %s provider config: %w", providerType, err)
	}

	return e.New(pc.cfg, providerName, config)
}

func (pc *providerController) SeedDefaultProviders(ctx context.Context, userID int64) error {
	if pc.cfg.BedrockConfig == "" {
		return nil
	}
	if !pc.cfg.BedrockDefaultAuth && pc.cfg.BedrockBearerToken == "" &&
		(pc.cfg.BedrockAccessKey == "" || pc.cfg.BedrockSecretKey == "") {
		return nil
	}

	bedrockCfg, ok := pc.defaultConfigs[provider.ProviderBedrock]
	if !ok {
		return nil
	}

	rawConfig, err := json.Marshal(bedrockCfg)
	if err != nil {
		return fmt.Errorf("failed to marshal bedrock config: %w", err)
	}

	prvname := bedrockCfg.Name
	if prvname == "" {
		prvname = string(provider.DefaultProviderNameBedrock)
	}
	existing, err := pc.db.GetUserProviderByName(ctx, database.GetUserProviderByNameParams{
		Name:   prvname,
		UserID: userID,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("failed to get provider '%s' from database: %w", prvname, err)
	}
	if err != nil {
		_, err = pc.db.CreateProvider(ctx, database.CreateProviderParams{
			UserID: userID,
			Type:   database.ProviderType(provider.ProviderBedrock),
			Name:   prvname,
			Config: rawConfig,
		})
		return err
	}

	_, err = pc.db.UpdateUserProvider(ctx, database.UpdateUserProviderParams{
		ID:     existing.ID,
		UserID: userID,
		Config: rawConfig,
		Name:   existing.Name,
	})
	return err
}

// MUST stay in sync with the frontend provider form schema (settings-provider.tsx).
const maxProviderNameLen = 50

func validateProviderName(prvname provider.ProviderName) (provider.ProviderName, error) {
	trimmed := strings.TrimSpace(string(prvname))
	if trimmed == "" {
		return "", fmt.Errorf("provider name is required")
	}
	if utf8.RuneCountInString(trimmed) > maxProviderNameLen {
		return "", fmt.Errorf("provider name must not exceed %d characters", maxProviderNameLen)
	}
	return provider.ProviderName(trimmed), nil
}

func (pc *providerController) CreateProvider(
	ctx context.Context,
	userID int64,
	prvname provider.ProviderName,
	prvtype provider.ProviderType,
	config *pconfig.ProviderConfig,
) (database.Provider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.CreateProvider")
	defer span.End()

	var (
		err    error
		result database.Provider
	)

	if prvname, err = validateProviderName(prvname); err != nil {
		return result, err
	}

	if !pc.ListTypes().Contains(prvtype) {
		return result, fmt.Errorf("provider type '%s' is not available", prvtype)
	}

	if config, err = pc.patchProviderConfig(prvtype, config); err != nil {
		return result, fmt.Errorf("failed to patch provider config: %w", err)
	}

	if err = config.Validate(); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateToolReasoning(prvtype.ReasoningProvider()); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateThinkingAgreement(prvtype.ReasoningProvider()); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateReasoningOff(prvtype.ReasoningProvider()); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateThinkingBudget(prvtype.ReasoningProvider(), ModelPrefix(pc.cfg, prvtype)); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	rawConfig, err := json.Marshal(config)
	if err != nil {
		return result, fmt.Errorf("failed to marshal provider config: %w", err)
	}

	result, err = pc.db.CreateProvider(ctx, database.CreateProviderParams{
		UserID: userID,
		Type:   database.ProviderType(prvtype),
		Name:   string(prvname),
		Config: rawConfig,
	})
	if err != nil {
		return result, fmt.Errorf("failed to create provider: %w", err)
	}

	return result, nil
}

func (pc *providerController) UpdateProvider(
	ctx context.Context,
	userID int64,
	prvID int64,
	prvname provider.ProviderName,
	config *pconfig.ProviderConfig,
) (database.Provider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.UpdateProvider")
	defer span.End()

	var (
		err    error
		result database.Provider
	)

	if prvname, err = validateProviderName(prvname); err != nil {
		return result, err
	}

	prv, err := pc.db.GetUserProvider(ctx, database.GetUserProviderParams{
		ID:     prvID,
		UserID: userID,
	})
	if err != nil {
		return result, fmt.Errorf("failed to get provider: %w", err)
	}
	prvtype := provider.ProviderType(prv.Type)

	if config, err = pc.patchProviderConfig(prvtype, config); err != nil {
		return result, fmt.Errorf("failed to patch provider config: %w", err)
	}

	if err = config.Validate(); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateToolReasoning(prvtype.ReasoningProvider()); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateThinkingAgreement(prvtype.ReasoningProvider()); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateReasoningOff(prvtype.ReasoningProvider()); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	if err = config.ValidateThinkingBudget(prvtype.ReasoningProvider(), ModelPrefix(pc.cfg, prvtype)); err != nil {
		return result, fmt.Errorf("invalid provider config: %w", err)
	}

	rawConfig, err := json.Marshal(config)
	if err != nil {
		return result, fmt.Errorf("failed to marshal provider config: %w", err)
	}

	result, err = pc.db.UpdateUserProvider(ctx, database.UpdateUserProviderParams{
		ID:     prvID,
		UserID: userID,
		Name:   string(prvname),
		Config: rawConfig,
	})
	if err != nil {
		return result, fmt.Errorf("failed to update provider: %w", err)
	}

	return result, nil
}

func (pc *providerController) DeleteProvider(
	ctx context.Context,
	userID int64,
	prvID int64,
) (database.Provider, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.DeleteProvider")
	defer span.End()

	result, err := pc.db.DeleteUserProvider(ctx, database.DeleteUserProviderParams{
		ID:     prvID,
		UserID: userID,
	})
	if err != nil {
		return result, fmt.Errorf("failed to delete provider: %w", err)
	}

	return result, nil
}

func (pc *providerController) TestAgent(
	ctx context.Context,
	prvtype provider.ProviderType,
	agentType pconfig.ProviderOptionsType,
	config *pconfig.AgentConfig,
	simple *pconfig.AgentConfig,
) (tester.AgentTestResults, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.TestAgent")
	defer span.End()

	var result tester.AgentTestResults

	// Create provider config with single agent configuration
	testConfig := &pconfig.ProviderConfig{}

	// Set the agent config to the appropriate field based on agent type
	switch agentType {
	case pconfig.OptionsTypeSimple:
		testConfig.Simple = config
	case pconfig.OptionsTypeSimpleJSON:
		testConfig.SimpleJSON = config
	case pconfig.OptionsTypePrimaryAgent:
		testConfig.PrimaryAgent = config
	case pconfig.OptionsTypeAssistant:
		testConfig.Assistant = config
	case pconfig.OptionsTypeGenerator:
		testConfig.Generator = config
	case pconfig.OptionsTypeRefiner:
		testConfig.Refiner = config
	case pconfig.OptionsTypeAdviser:
		testConfig.Adviser = config
	case pconfig.OptionsTypeReflector:
		testConfig.Reflector = config
	case pconfig.OptionsTypeSearcher:
		testConfig.Searcher = config
	case pconfig.OptionsTypeEnricher:
		testConfig.Enricher = config
	case pconfig.OptionsTypeCoder:
		testConfig.Coder = config
	case pconfig.OptionsTypeInstaller:
		testConfig.Installer = config
	case pconfig.OptionsTypePentester:
		testConfig.Pentester = config
	default:
		return result, fmt.Errorf("unsupported agent type: %s", agentType)
	}

	if testConfig.Simple == nil {
		testConfig.Simple = simple
	}

	// Patch with defaults
	patchedConfig, err := pc.patchProviderConfig(prvtype, testConfig)
	if err != nil {
		return result, fmt.Errorf("failed to patch provider config: %w", err)
	}

	// Create temporary provider for testing using existing provider logic
	providerName := provider.ProviderName("test-provider")
	tempProvider, err := pc.buildProviderFromConfig(prvtype, providerName, patchedConfig)
	if err != nil {
		return result, fmt.Errorf("failed to create provider for testing: %w", err)
	}

	// Run tests for specific agent type only
	results, err := tester.TestProvider(
		ctx,
		tempProvider,
		tester.WithAgentTypes(agentType),
		tester.WithVerbose(false),
		tester.WithParallelWorkers(defaultTestParallelWorkersNumber),
	)
	if err != nil {
		return result, fmt.Errorf("failed to test agent: %w", err)
	}

	// Extract results for the specific agent type
	switch agentType {
	case pconfig.OptionsTypeSimple:
		result = results.Simple
	case pconfig.OptionsTypeSimpleJSON:
		result = results.SimpleJSON
	case pconfig.OptionsTypePrimaryAgent:
		result = results.PrimaryAgent
	case pconfig.OptionsTypeAssistant:
		result = results.Assistant
	case pconfig.OptionsTypeGenerator:
		result = results.Generator
	case pconfig.OptionsTypeRefiner:
		result = results.Refiner
	case pconfig.OptionsTypeAdviser:
		result = results.Adviser
	case pconfig.OptionsTypeReflector:
		result = results.Reflector
	case pconfig.OptionsTypeSearcher:
		result = results.Searcher
	case pconfig.OptionsTypeEnricher:
		result = results.Enricher
	case pconfig.OptionsTypeCoder:
		result = results.Coder
	case pconfig.OptionsTypeInstaller:
		result = results.Installer
	case pconfig.OptionsTypePentester:
		result = results.Pentester
	default:
		return result, fmt.Errorf("unexpected agent type: %s", agentType)
	}

	return result, nil
}

func (pc *providerController) TestProvider(
	ctx context.Context,
	prvtype provider.ProviderType,
	config *pconfig.ProviderConfig,
) (tester.ProviderTestResults, error) {
	ctx, span := obs.Observer.NewSpan(ctx, obs.SpanKindInternal, "providers.TestProvider")
	defer span.End()

	var results tester.ProviderTestResults

	// Patch config with defaults
	patchedConfig, err := pc.patchProviderConfig(prvtype, config)
	if err != nil {
		return results, fmt.Errorf("failed to patch provider config: %w", err)
	}

	// Create provider for testing
	providerName := provider.ProviderName("test-provider")
	testProvider, err := pc.buildProviderFromConfig(prvtype, providerName, patchedConfig)
	if err != nil {
		return results, fmt.Errorf("failed to create provider for testing: %w", err)
	}

	// Run full provider testing
	results, err = tester.TestProvider(
		ctx,
		testProvider,
		tester.WithVerbose(false),
		tester.WithParallelWorkers(defaultTestParallelWorkersNumber),
	)
	if err != nil {
		return results, fmt.Errorf("failed to test provider: %w", err)
	}

	return results, nil
}

func (pc *providerController) patchProviderConfig(
	prvtype provider.ProviderType,
	config *pconfig.ProviderConfig,
) (*pconfig.ProviderConfig, error) {
	var (
		defaultCfg *pconfig.ProviderConfig
		ok         bool
	)

	if defaultCfg, ok = pc.defaultConfigs[prvtype]; !ok {
		if reason, hasReason := pc.defaultConfigErrors[prvtype]; hasReason {
			return nil, fmt.Errorf(
				"provider type '%s' has no default config because it failed to load at startup: %w",
				prvtype.String(), reason,
			)
		}
		return nil, fmt.Errorf("default provider config not found for type: %s", prvtype.String())
	}

	if config == nil {
		return defaultCfg, nil
	}

	if config.Simple == nil {
		config.Simple = defaultCfg.Simple
	}
	if config.SimpleJSON == nil {
		config.SimpleJSON = defaultCfg.SimpleJSON
	}
	if config.PrimaryAgent == nil {
		config.PrimaryAgent = defaultCfg.PrimaryAgent
	}
	if config.Assistant == nil {
		config.Assistant = defaultCfg.Assistant
	}
	if config.Generator == nil {
		config.Generator = defaultCfg.Generator
	}
	if config.Refiner == nil {
		config.Refiner = defaultCfg.Refiner
	}
	if config.Adviser == nil {
		config.Adviser = defaultCfg.Adviser
	}
	if config.Reflector == nil {
		config.Reflector = defaultCfg.Reflector
	}
	if config.Searcher == nil {
		config.Searcher = defaultCfg.Searcher
	}
	if config.Enricher == nil {
		config.Enricher = defaultCfg.Enricher
	}
	if config.Coder == nil {
		config.Coder = defaultCfg.Coder
	}
	if config.Installer == nil {
		config.Installer = defaultCfg.Installer
	}
	if config.Pentester == nil {
		config.Pentester = defaultCfg.Pentester
	}

	config.SetDefaultOptions(defaultCfg.GetDefaultOptions())

	return config, nil
}

func (pc *providerController) buildProviderFromConfig(
	prvtype provider.ProviderType,
	prvname provider.ProviderName,
	config *pconfig.ProviderConfig,
) (provider.Provider, error) {
	e, ok := entryForType(prvtype)
	if !ok {
		return nil, fmt.Errorf("unknown provider type: %s", prvtype)
	}

	return e.New(pc.cfg, prvname, config)
}

func newAtomicInt64(seed int64) *atomic.Int64 {
	var number atomic.Int64

	if seed == 0 {
		bigID, err := rand.Int(rand.Reader, big.NewInt(math.MaxInt64))
		if err != nil {
			return &number
		}
		seed = bigID.Int64()
	}

	number.Store(seed)
	return &number
}

// setupCallTimeout bounds each of the image, language and title calls that set up a flow or
// an assistant, and toolCallIDDetectionTimeout the detection of its tool call id template. A
// step its bound cuts takes its default and leaves the next step a whole bound of its own.
// They are sized for a self-hosted model on a CPU at about 50 s a call: a call and one retry,
// and the eleven calls a detection makes at most — a test of the declared template, five
// collectors such a model answers one after another, and five pattern requests. A provider
// that never answers holds a new flow at most 16 minutes and a new assistant at most 14.
var (
	setupCallTimeout           = 2 * time.Minute
	toolCallIDDetectionTimeout = 10 * time.Minute
)

var errSetupCallsTimedOut = errors.New("a setup call of the model took too long")

func withSetupBound(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, bound, errSetupCallsTimedOut)
}

// callerGone reports whether ctx ended for its caller, not for the bound of a setup step.
// A failed image, language or title call fails the creation only then; the tool call id
// template has its own rule in setupToolCallIDTemplate.
func callerGone(ctx context.Context) bool {
	cause := context.Cause(ctx)
	return cause != nil && !errors.Is(cause, errSetupCallsTimedOut)
}

func logSetupDefault(ctx context.Context, flowID int64, what, value string, err error) {
	logrus.WithContext(ctx).WithError(err).WithFields(logrus.Fields{
		"flow_id": flowID,
		"default": value,
	}).Warnf("the model did not answer the %s of a new flow; taking the default", what)
}

func (pc *providerController) setupImage(
	ctx context.Context, prv provider.Provider, prompter templates.Prompter, flowID int64, input string,
) (string, error) {
	policy := newImagePolicy(pc.cfg, pc.docker.GetDefaultImage())

	image := policy.pentestImage()
	if policy.skipsModel() {
		return image, nil
	}

	imageTmpl, err := prompter.RenderTemplate(templates.PromptTypeImageChooser, map[string]any{
		"DefaultImage":           pc.docker.GetDefaultImage(),
		"DefaultImageForPentest": pc.cfg.DockerDefaultImageForPentest,
		"Input":                  input,
	})
	if err != nil {
		return "", fmt.Errorf("failed to get primary docker image template: %w", err)
	}

	callCtx, endCall := withSetupBound(ctx, setupCallTimeout)
	defer endCall()

	answer, err := callWithSetupRetries(callCtx, prv, pconfig.OptionsTypeSimple, imageTmpl)
	if err != nil {
		if callerGone(callCtx) {
			return "", fmt.Errorf("failed to select primary docker image via llm call: %w", err)
		}
		logSetupDefault(ctx, flowID, "image", image, err)
		return image, nil
	}

	image, rejected := policy.resolve(answer)
	if rejected {
		logrus.WithFields(logrus.Fields{
			"flow_id":  flowID,
			"answer":   strings.TrimSpace(answer),
			"fallback": image,
		}).Warn("docker image chosen by the model was rejected, falling back")
	}

	return image, nil
}

func setupLanguage(
	ctx context.Context, prv provider.Provider, prompter templates.Prompter, flowID int64, input string,
) (string, error) {
	languageTmpl, err := prompter.RenderTemplate(templates.PromptTypeLanguageChooser, map[string]any{
		"Input": input,
	})
	if err != nil {
		return "", fmt.Errorf("failed to get language template: %w", err)
	}

	callCtx, endCall := withSetupBound(ctx, setupCallTimeout)
	defer endCall()

	language, err := callWithSetupRetries(callCtx, prv, pconfig.OptionsTypeSimple, languageTmpl)
	if err != nil {
		if callerGone(callCtx) {
			return "", fmt.Errorf("failed to get language: %w", err)
		}
		logSetupDefault(ctx, flowID, "language", defaultSetupLanguage, err)
		return defaultSetupLanguage, nil
	}

	return strings.TrimSpace(language), nil
}

const defaultSetupLanguage = "English"

func setupTitle(
	ctx context.Context,
	prv provider.Provider,
	prompter templates.Prompter,
	flowID int64,
	input, language string,
) (string, error) {
	titleTmpl, err := prompter.RenderTemplate(templates.PromptTypeFlowDescriptor, map[string]any{
		"Input":       input,
		"Lang":        language,
		"CurrentTime": getCurrentTime(),
		"N":           flowTitleLength,
	})
	if err != nil {
		return "", fmt.Errorf("failed to get flow title template: %w", err)
	}

	callCtx, endCall := withSetupBound(ctx, setupCallTimeout)
	defer endCall()

	title, err := callWithSetupRetries(callCtx, prv, pconfig.OptionsTypeSimple, titleTmpl)
	if err != nil {
		if callerGone(callCtx) {
			return "", fmt.Errorf("failed to get flow title: %w", err)
		}
		title = titleFromInput(input, flowTitleLength)
		logSetupDefault(ctx, flowID, "title", title, err)
		return title, nil
	}

	return normalizeTitle(title), nil
}

// setupToolCallIDTemplate takes the template of the flow an assistant joins, or else the one
// the provider declares, when the detection fails. A model that cannot call tools at all
// fails the creation, because a flow cannot run on it, and so does a detection that ended
// with no samples within its bound when there is no flow template to fall back to; one the
// bound cut may only have met a slow model.
func setupToolCallIDTemplate(
	ctx context.Context, prv provider.Provider, prompter templates.Prompter, flowID int64, flowTemplate string,
) (string, error) {
	detectCtx, endDetect := withSetupBound(ctx, toolCallIDDetectionTimeout)
	defer endDetect()

	tcIDTemplate, err := prv.GetToolCallIDTemplate(detectCtx, prompter)
	if err == nil {
		return tcIDTemplate, nil
	}
	if callerGone(detectCtx) || isToolCallingRefused(err) {
		return "", wrapToolCallIDTemplateError(err)
	}
	if flowTemplate != "" {
		logrus.WithContext(ctx).WithError(err).WithFields(logrus.Fields{
			"flow_id":  flowID,
			"template": flowTemplate,
		}).Warn("the tool call id template of a new assistant could not be detected; taking the flow's")
		return flowTemplate, nil
	}
	if detectCtx.Err() == nil && strings.Contains(err.Error(), "no tool call ID samples collected") {
		return "", wrapToolCallIDTemplateError(err)
	}

	logSetupDefault(ctx, flowID, "tool call id template", toolCallIDTemplateOrDefault(tcIDTemplate), err)
	return tcIDTemplate, nil
}

func callWithSetupRetries(
	ctx context.Context,
	prv provider.Provider,
	opt pconfig.ProviderOptionsType,
	prompt string,
) (string, error) {
	return retryTransient(ctx, delayBetweenRetries, func() (string, error) {
		return prv.Call(ctx, opt, prompt)
	})
}
