package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pentagi/pkg/database"
	obs "pentagi/pkg/observability"
	"pentagi/pkg/providers"
	"pentagi/pkg/providers/embeddings"
	"pentagi/pkg/providers/pconfig"
	"pentagi/pkg/templates"
	"pentagi/pkg/tools"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lifecycleChain's chain blocks until cancelled when started is set, and otherwise answers err after delay.
type lifecycleChain struct {
	providers.AssistantProvider

	started   chan struct{}
	cancelled chan struct{}
	delay     time.Duration
	err       error
	stopErr   error
}

func (*lifecycleChain) Title() string                                      { return "assistant" }
func (*lifecycleChain) Language() string                                   { return "English" }
func (*lifecycleChain) ToolCallIDTemplate() string                         { return "call_%s" }
func (*lifecycleChain) Model(pconfig.ProviderOptionsType) string           { return "model" }
func (*lifecycleChain) PrepareAgentChain(context.Context) (int64, error)   { return 11, nil }
func (*lifecycleChain) Embedder() embeddings.Embedder                      { return unavailableEmbedder{} }
func (*lifecycleChain) SetAgentLogProvider(tools.AgentLogProvider)         {}
func (*lifecycleChain) SetMsgLogProvider(tools.MsgLogProvider)             {}
func (*lifecycleChain) SetFlowWorker(providers.FlowWorker)                 {}
func (*lifecycleChain) SetMsgChainID(int64)                                {}
func (*lifecycleChain) PutInputToAgentChain(context.Context, string) error { return nil }
func (*lifecycleChain) EnsureChainConsistency(context.Context) error       { return nil }

func (c *lifecycleChain) PerformAgentChain(ctx context.Context) error {
	if c.started == nil {
		time.Sleep(c.delay)

		return c.err
	}

	close(c.started)
	<-ctx.Done()
	close(c.cancelled)
	if c.stopErr != nil {
		return c.stopErr
	}

	return ctx.Err()
}

// lifecycleFlowWorker records the assistant it is given, or refuses it the way a finished flow does.
type lifecycleFlowWorker struct {
	noopFlowWorker

	refuses bool
	mx      sync.Mutex
	added   AssistantWorker
}

func (w *lifecycleFlowWorker) AddAssistant(_ context.Context, aw AssistantWorker) error {
	if w.refuses {
		return fmt.Errorf("flow %d: %w", w.flowID, ErrFlowAlreadyStopped)
	}

	w.mx.Lock()
	defer w.mx.Unlock()
	w.added = aw

	return nil
}

func (w *lifecycleFlowWorker) registered() AssistantWorker {
	w.mx.Lock()
	defer w.mx.Unlock()

	return w.added
}

func TestAssistant_BuildAssistantWorker_MarksTheRowFailedOnlyForAFault(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	updateErr := errors.New("update failed")

	for _, tc := range []struct {
		name       string
		q          *lifecycleQuerier
		fw         *lifecycleFlowWorker
		wantErr    error
		wantFailed bool
	}{
		{
			name:       "a build that breaks marks the row it was given failed",
			q:          &lifecycleQuerier{updateErr: updateErr},
			fw:         &lifecycleFlowWorker{},
			wantErr:    updateErr,
			wantFailed: true,
		},
		{
			name:    "a flow that finished meanwhile leaves the row to its finish",
			q:       &lifecycleQuerier{},
			fw:      &lifecycleFlowWorker{refuses: true},
			wantErr: ErrFlowAlreadyStopped,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})}
			awc := lifecycleAssistantCtx(tc.q, &lifecycleProviders{provider: chain})
			awc.fw = tc.fw
			pub := awc.subs.(*cascadeFakeSubscriptions).pub

			assistant, err := reserveAssistant(context.Background(), awc)
			require.NoError(t, err)

			_, err = buildAssistantWorker(context.Background(), assistant, awc)

			require.ErrorIs(t, err, tc.wantErr)
			select {
			case <-chain.started:
				t.Fatal("an assistant that was not built ran its chain")
			default:
			}
			created, updated := pub.assistants()
			assert.Empty(t, created)
			if !tc.wantFailed {
				assert.Empty(t, tc.q.recordedStatuses())

				return
			}
			assert.Equal(t, []database.UpdateAssistantStatusParams{
				{Status: database.AssistantStatusFailed, ID: lifecycleAssistantID},
			}, tc.q.statusCalls)
			require.Len(t, updated, 1, "the caller was already told the assistant exists, so it is told it failed")
			assert.Equal(t, database.AssistantStatusFailed, updated[0].Status)
		})
	}
}

func TestAssistant_BuildAssistantWorker_TakesAFirstTurnStoppedWithAnErrorOfItsOwnAsStopped(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	chain := &lifecycleChain{
		started:   make(chan struct{}),
		cancelled: make(chan struct{}),
		stopErr:   errors.New("pq: canceling statement due to user request"),
	}
	q := &lifecycleQuerier{}
	flow := &lifecycleFlowWorker{}
	awc := lifecycleAssistantCtx(q, &lifecycleProviders{provider: chain})
	awc.fw = flow
	assistant, err := reserveAssistant(context.Background(), awc)
	require.NoError(t, err)

	built := make(chan error, 1)
	go func() {
		_, err := buildAssistantWorker(context.Background(), assistant, awc)
		built <- err
	}()
	controllerReceive(t, chain.started, "the first turn")

	require.NoError(t, flow.registered().Stop(context.Background()))

	require.NoError(t, controllerReceive(t, built, "the start to end"))
	assert.NotContains(t, q.recordedStatuses(), database.AssistantStatusFailed)
}

func TestAssistant_BuildAssistantWorker_PutsTheQuestionAndTheCauseOnTheLogOfAFailedStart(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	question := lifecycleNote{msgType: database.MsglogTypeInput, msg: "run the scan"}
	report := func(cause string) lifecycleNote {
		return lifecycleNote{msgType: database.MsglogTypeReport, msg: "The assistant could not start: " + cause}
	}
	reset := errors.New("connection reset")
	updateErr := errors.New("update failed")
	refused := errors.New("the model refused the request")

	for _, tc := range []struct {
		name       string
		q          *lifecycleQuerier
		chain      *lifecycleChain
		fw         *lifecycleFlowWorker
		wantErr    error
		wantFailed bool
		want       []lifecycleNote
	}{
		{
			name:       "a user that cannot be read",
			q:          &lifecycleQuerier{userErr: reset},
			wantErr:    reset,
			chain:      &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})},
			fw:         &lifecycleFlowWorker{},
			wantFailed: true,
			want:       []lifecycleNote{question, report("failed to get user 7: connection reset")},
		},
		{
			name:       "a flow without its primary container",
			q:          &lifecycleQuerier{containerErr: sql.ErrNoRows},
			wantErr:    sql.ErrNoRows,
			chain:      &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})},
			fw:         &lifecycleFlowWorker{},
			wantFailed: true,
			want: []lifecycleNote{
				question, report("failed to get flow primary container: sql: no rows in result set"),
			},
		},
		{
			name:       "a setup that breaks before the first turn",
			q:          &lifecycleQuerier{updateErr: updateErr},
			wantErr:    updateErr,
			chain:      &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})},
			fw:         &lifecycleFlowWorker{},
			wantFailed: true,
			want:       []lifecycleNote{question, report("failed to update assistant in DB: update failed")},
		},
		{
			name:       "a first turn that fails before it logs the question",
			q:          &lifecycleQuerier{useAgentsErr: reset},
			chain:      &lifecycleChain{},
			wantErr:    reset,
			fw:         &lifecycleFlowWorker{noopFlowWorker: noopFlowWorker{flowID: 42}},
			wantFailed: true,
			want: []lifecycleNote{question, report("failed to run assistant worker: " +
				"failed to update assistant use agents: connection reset")},
		},
		{
			name:       "a first turn that fails while its creation waits keeps the question it logged",
			q:          &lifecycleQuerier{},
			chain:      &lifecycleChain{err: refused},
			wantErr:    refused,
			fw:         &lifecycleFlowWorker{noopFlowWorker: noopFlowWorker{flowID: 42}},
			wantFailed: true,
			want: []lifecycleNote{question, report("failed to run assistant worker: " +
				"failed to perform agent chain: the model refused the request")},
		},
		{
			name:    "a flow finished by its owner meanwhile",
			q:       &lifecycleQuerier{},
			chain:   &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})},
			fw:      &lifecycleFlowWorker{refuses: true},
			wantErr: ErrFlowAlreadyStopped,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			awc := lifecycleAssistantCtx(tc.q, &lifecycleProviders{provider: tc.chain})
			awc.fw = tc.fw
			logs := awc.aslc.(*lifecycleLogController)

			assistant, err := reserveAssistant(context.Background(), awc)
			require.NoError(t, err)

			_, err = buildAssistantWorker(context.Background(), assistant, awc)

			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.want, logs.log.recorded())
			for _, opened := range logs.openedLogs() {
				assert.Equal(t, [2]int64{42, lifecycleAssistantID}, opened, "the note goes to this assistant's log")
			}
			assert.Equal(t, tc.wantFailed, slices.Contains(tc.q.recordedStatuses(), database.AssistantStatusFailed))
		})
	}
}

func TestAssistant_BuildAssistantWorker_OffersTheFlowTemplateOnlyOnTheFlowProvider(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct {
		name string
		flow database.Flow
		want string
	}{
		{name: "the flow's own provider", want: "{r:9:x}",
			flow: database.Flow{ModelProviderName: "custom", ModelProviderType: "custom", ToolCallIDTemplate: "{r:9:x}"}},
		{name: "a provider of another type",
			flow: database.Flow{ModelProviderName: "custom", ModelProviderType: "anthropic", ToolCallIDTemplate: "toolu_{r:24:b}"}},
		{name: "another provider of the same type",
			flow: database.Flow{ModelProviderName: "gateway", ModelProviderType: "custom", ToolCallIDTemplate: "{r:9:x}"}},
		{name: "a flow without a template",
			flow: database.Flow{ModelProviderName: "custom", ModelProviderType: "custom"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &lifecycleQuerier{flow: tc.flow, updateErr: errors.New("the build stops after the provider")}
			provs := &lifecycleProviders{provider: &lifecycleChain{}}
			awc := lifecycleAssistantCtx(q, provs)
			awc.fw = &lifecycleFlowWorker{}

			assistant, err := reserveAssistant(context.Background(), awc)
			require.NoError(t, err)

			_, err = buildAssistantWorker(context.Background(), assistant, awc)

			require.ErrorIs(t, err, q.updateErr)
			assert.Equal(t, []string{tc.want}, provs.templates)
		})
	}

	t.Run("a flow that cannot be read fails the assistant before any model call", func(t *testing.T) {
		q := &lifecycleQuerier{flowErr: errors.New("connection reset")}
		provs := &lifecycleProviders{provider: &lifecycleChain{}}
		awc := lifecycleAssistantCtx(q, provs)

		assistant, err := reserveAssistant(context.Background(), awc)
		require.NoError(t, err)

		_, err = buildAssistantWorker(context.Background(), assistant, awc)

		require.ErrorIs(t, err, q.flowErr)
		assert.Equal(t, []database.AssistantStatus{database.AssistantStatusFailed}, q.recordedStatuses())
		assert.Empty(t, provs.templates)
	})
}

func TestAssistant_BuildAssistantWorker_RegistersAWorkerItsOwnerCanEnd(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct {
		name string
		end  func(AssistantWorker) error
	}{
		{name: "finished while its first input runs", end: func(aw AssistantWorker) error {
			return aw.Finish(context.Background())
		}},
		{name: "stopped while its first input runs", end: func(aw AssistantWorker) error {
			return aw.Stop(context.Background())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})}
			q := &lifecycleQuerier{}
			fw := &lifecycleFlowWorker{noopFlowWorker: noopFlowWorker{flowID: 42}}
			awc := lifecycleAssistantCtx(q, &lifecycleProviders{provider: chain})
			awc.fw = fw

			assistant, err := reserveAssistant(context.Background(), awc)
			require.NoError(t, err)

			built := make(chan error, 1)
			go func() {
				_, err := buildAssistantWorker(context.Background(), assistant, awc)
				built <- err
			}()
			controllerReceive(t, chain.started, "the assistant chain to start")

			registered := fw.registered()
			require.NotNil(t, registered,
				"a running chain the flow does not know about cannot be stopped by deleting its assistant")
			require.NoError(t, tc.end(registered))
			controllerReceive(t, chain.cancelled, "the chain of the ended worker to stop")
			require.NoError(t, controllerReceive(t, built, "the build to return"), "an owner's stop is not a failed build")
			assert.NotContains(t, q.recordedStatuses(), database.AssistantStatusFailed)
			require.NoError(t, registered.Finish(context.Background()))
		})
	}
}

func loadRestoredAssistant(
	t *testing.T, q database.Querier, status database.AssistantStatus,
	log *lifecycleAssistantLog, chain providers.AssistantProvider,
) (AssistantWorker, error) {
	t.Helper()
	obs.InitObserver(context.Background(), nil, nil, nil)

	awc := assistantWorkerCtx{
		userID:        7,
		flowID:        42,
		fw:            &noopFlowWorker{flowID: 42},
		prompter:      templates.NewDefaultPrompter(),
		flowWorkerCtx: lifecycleAssistantCtx(q, &lifecycleProviders{provider: chain}).flowWorkerCtx,
	}
	awc.aslc = &lifecycleLogController{log: log}

	aw, err := LoadAssistantWorker(context.Background(), database.Assistant{
		ID:                5,
		FlowID:            42,
		Status:            status,
		Functions:         []byte("{}"),
		MsgchainID:        sql.NullInt64{Int64: 11, Valid: true},
		ModelProviderName: "custom",
	}, awc)
	if aw != nil {
		t.Cleanup(func() { _ = aw.Finish(context.Background()) })
	}

	return aw, err
}

func TestAssistant_PutInput_RefusesAMessageWhoseCallerLeftBeforeItsTurn(t *testing.T) {
	log := &lifecycleAssistantLog{}
	worker, err := loadRestoredAssistant(t, &lifecycleQuerier{}, database.AssistantStatusWaiting, log, &lifecycleChain{})
	require.NoError(t, err)

	for range 16 {
		gone, hangUp := context.WithCancel(t.Context())
		hangUp()

		require.ErrorIs(t, worker.PutInput(gone, "go on", false, nil), context.Canceled)
		assert.Never(t, func() bool { return len(log.recorded()) > 0 }, 20*time.Millisecond, time.Millisecond,
			"a caller told the message was refused must not see it run")
	}
}

func reportNotes(log *lifecycleAssistantLog) []lifecycleNote {
	var found []lifecycleNote
	for _, note := range log.recorded() {
		if note.msgType == database.MsglogTypeReport {
			found = append(found, note)
		}
	}

	return found
}

func TestAssistant_LoadAssistantWorker_NotesARunTheRestartCutShort(t *testing.T) {
	connReset := errors.New("connection reset")
	waiting := []database.AssistantStatus{database.AssistantStatusWaiting}

	for _, tc := range []struct {
		name         string
		status       database.AssistantStatus
		q            *lifecycleQuerier
		logErr       error
		wantErr      error
		wantStatuses []database.AssistantStatus
		wantNotes    []lifecycleNote
	}{
		{
			name:         "an assistant restored mid-run says its reply was cut short",
			status:       database.AssistantStatusRunning,
			q:            &lifecycleQuerier{},
			wantStatuses: waiting,
			wantNotes:    []lifecycleNote{{msgType: database.MsglogTypeReport, msg: interruptedRunNote}},
		},
		{
			name:         "an assistant restored while waiting is not marked",
			status:       database.AssistantStatusWaiting,
			q:            &lifecycleQuerier{},
			wantStatuses: waiting,
		},
		{
			name:         "a note that cannot be stored does not keep the assistant from loading",
			status:       database.AssistantStatusRunning,
			q:            &lifecycleQuerier{},
			logErr:       connReset,
			wantStatuses: waiting,
		},
		{
			name:    "no note is left when the assistant could not be set waiting",
			status:  database.AssistantStatusRunning,
			q:       &lifecycleQuerier{statusErr: connReset},
			wantErr: connReset,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &lifecycleAssistantLog{err: tc.logErr}

			aw, err := loadRestoredAssistant(t, tc.q, tc.status, log, &lifecycleChain{})

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, log.recorded(), "a note written before a failed load repeats on every restart")

				return
			}
			require.NoError(t, err)
			assert.NotNil(t, aw)
			assert.Equal(t, tc.wantStatuses, tc.q.recordedStatuses())
			assert.Equal(t, tc.wantNotes, log.recorded())
		})
	}
}

func TestAssistant_NoteInterruptedRun_WritesTheOwedNoteBeforeTheNextMessage(t *testing.T) {
	log := &lifecycleAssistantLog{err: errors.New("connection reset")}

	aw, err := loadRestoredAssistant(t, &lifecycleQuerier{}, database.AssistantStatusRunning, log, &lifecycleChain{})
	require.NoError(t, err)
	require.Empty(t, log.recorded())

	log.recovers()
	require.NoError(t, aw.PutInput(context.Background(), "go on", false, nil))

	require.Eventually(t, func() bool { return len(reportNotes(log)) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, lifecycleNote{msgType: database.MsglogTypeReport, msg: interruptedRunNote}, log.recorded()[0],
		"the note belongs above the message it explains")

	require.NoError(t, aw.PutInput(context.Background(), "and again", false, nil))
	assert.Never(t, func() bool { return len(reportNotes(log)) > 1 }, time.Second, 20*time.Millisecond)
}

func TestAssistant_ReportFailure_ReachesExactlyOneOfCallerAndLog(t *testing.T) {
	overloaded := errors.New("529: overloaded")

	for _, tc := range []struct {
		name     string
		delay    time.Duration
		toCaller bool
	}{
		{name: "a failure after the input was taken goes to the log", delay: assistantInputTimeout + 300*time.Millisecond},
		{name: "a failure at once goes to the caller only", delay: 50 * time.Millisecond, toCaller: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &lifecycleAssistantLog{}
			aw, err := loadRestoredAssistant(t, &lifecycleQuerier{}, database.AssistantStatusWaiting, log,
				&lifecycleChain{delay: tc.delay, err: overloaded})
			require.NoError(t, err)

			err = aw.PutInput(context.Background(), "scan the host", false, nil)

			if tc.toCaller {
				require.ErrorIs(t, err, overloaded)
				assert.Never(t, func() bool { return len(reportNotes(log)) > 0 }, 200*time.Millisecond, 10*time.Millisecond)

				return
			}
			require.NoError(t, err)
			require.Eventually(t, func() bool { return len(reportNotes(log)) == 1 }, 5*time.Second, 10*time.Millisecond)
			assert.Contains(t, reportNotes(log)[0].msg, "529: overloaded")
		})
	}
}

func TestAssistant_Finish_WaitsOutATurnThatIgnoresItsCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		window := &stopWindow{name: "the agent", at: make(chan struct{}), gate: make(chan struct{})}
		q := &lifecycleQuerier{}
		worker, err := loadRestoredAssistant(t, q, database.AssistantStatusWaiting, &lifecycleAssistantLog{},
			&stopWindowChain{window: window})
		require.NoError(t, err)

		answered := make(chan error, 1)
		go func() { answered <- worker.PutInput(context.Background(), "scan the host", false, nil) }()
		controllerReceive(t, window.at, "the turn to reach the agent")

		finished := make(chan error, 1)
		go func() { finished <- worker.Finish(context.Background()) }()
		time.Sleep(time.Minute)
		close(window.gate)

		require.NoError(t, controllerReceive(t, finished, "the Finish to return"))
		_ = controllerReceive(t, answered, "the message to be answered")
		assert.Equal(t, database.AssistantStatus("finished"), q.currentRow(),
			"the row of the finished assistant reads as if it took messages")
	})
}

type unwindingChain struct {
	lifecycleChain

	entered chan struct{}
	runs    atomic.Int64
}

func (c *unwindingChain) PerformAgentChain(ctx context.Context) error {
	if c.runs.Add(1)%2 == 0 {
		return nil
	}

	c.entered <- struct{}{}
	<-ctx.Done()
	time.Sleep(300 * time.Microsecond)

	return ctx.Err()
}

func TestAssistant_Stop_SurvivesAMessageTakenAsTheRunEnds(t *testing.T) {
	chain := &unwindingChain{entered: make(chan struct{}, 1)}
	aw, err := loadRestoredAssistant(t, &lifecycleQuerier{}, database.AssistantStatusWaiting, &lifecycleAssistantLog{}, chain)
	require.NoError(t, err)

	for range 200 {
		var answers sync.WaitGroup
		answers.Add(2)
		go func() {
			defer answers.Done()
			_ = aw.PutInput(context.Background(), "first", false, nil)
		}()
		controllerReceive(t, chain.entered, "the first run")

		go func() {
			defer answers.Done()
			_ = aw.PutInput(context.Background(), "second", false, nil)
		}()
		time.Sleep(50 * time.Microsecond)

		require.NoError(t, aw.Stop(context.Background()))
		answers.Wait()
	}
}

// stopWindow holds one step of a turn of the assistant for the Stop to land in it.
type stopWindow struct {
	name string
	at   chan struct{}
	gate chan struct{}
}

func (w *stopWindow) hold(name string) {
	if w.name == name {
		close(w.at)
		<-w.gate
	}
}

type stopWindowQuerier struct {
	*lifecycleQuerier

	window *stopWindow
}

func (q *stopWindowQuerier) UpdateAssistantStatus(
	ctx context.Context, arg database.UpdateAssistantStatusParams,
) (database.Assistant, error) {
	if arg.Status == database.AssistantStatusRunning {
		q.window.hold("the status write")
	}

	return q.lifecycleQuerier.UpdateAssistantStatus(ctx, arg)
}

type stopWindowLog struct {
	*lifecycleAssistantLog

	window *stopWindow
}

func (l *stopWindowLog) PutFlowAssistantMsg(ctx context.Context, msgType database.MsglogType, thinking, msg string) (int64, error) {
	if msgType == database.MsglogTypeInput {
		l.window.hold("the message write")
	}

	return l.lifecycleAssistantLog.PutFlowAssistantMsg(ctx, msgType, thinking, msg)
}

type stopWindowChain struct {
	lifecycleChain

	window *stopWindow
}

func (c *stopWindowChain) PutInputToAgentChain(ctx context.Context, _ string) error {
	c.window.hold("the chain write")

	return ctx.Err()
}

func (c *stopWindowChain) PerformAgentChain(ctx context.Context) error {
	c.window.hold("the agent")
	<-ctx.Done()

	return ctx.Err()
}

func TestAssistant_Stop_LeavesTheRowWaitingWhereverItLands(t *testing.T) {
	for _, name := range []string{"the status write", "the message write", "the chain write", "the agent"} {
		t.Run(name, func(t *testing.T) {
			window := &stopWindow{name: name, at: make(chan struct{}), gate: make(chan struct{})}
			base := &lifecycleQuerier{}
			log := &lifecycleAssistantLog{}
			worker, err := loadRestoredAssistant(t, &stopWindowQuerier{lifecycleQuerier: base, window: window},
				database.AssistantStatusWaiting, log, &stopWindowChain{window: window})
			require.NoError(t, err)
			worker.(*assistantWorker).aslw = &stopWindowLog{lifecycleAssistantLog: log, window: window}

			answered := make(chan error, 1)
			go func() { answered <- worker.PutInput(context.Background(), "scan the host", false, nil) }()
			controllerReceive(t, window.at, "the step to be reached")

			stopped := make(chan error, 1)
			go func() { stopped <- worker.Stop(context.Background()) }()
			time.Sleep(20 * time.Millisecond)
			close(window.gate)

			require.NoError(t, controllerReceive(t, stopped, "the stop"))
			_ = controllerReceive(t, answered, "the message to be answered")

			statuses := base.recordedStatuses()
			require.NotEmpty(t, statuses)
			assert.Equal(t, database.AssistantStatusWaiting, statuses[len(statuses)-1],
				"a row left running locks the composer and a second Stop has no run to end")
		})
	}
}

type outageChain struct {
	lifecycleChain

	q     *lifecycleQuerier
	isHit atomic.Bool
}

func (c *outageChain) PerformAgentChain(context.Context) error {
	if c.isHit.Swap(true) {
		return nil
	}
	c.q.goesDown()

	return errRowsRefused
}

func stoppableAssistant(t *testing.T, q *lifecycleQuerier, chain providers.AssistantProvider) (*assistantWorker, *logtest.Hook) {
	t.Helper()

	worker, err := loadRestoredAssistant(t, q, database.AssistantStatusWaiting, &lifecycleAssistantLog{}, chain)
	require.NoError(t, err)

	logger, warnings := logtest.NewNullLogger()
	aw := worker.(*assistantWorker)
	aw.logger = logger.WithField("assistant_id", aw.id)

	return aw, warnings
}

func TestAssistant_Stop_LeavesWaitingWhatTheDatabaseLeftBehindATurn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		chain        func(*lifecycleQuerier) providers.AssistantProvider
		arrange      func(*lifecycleQuerier)
		isCallerGone bool
		before       database.AssistantStatus
	}{
		{
			name:  "a refused write at the end of a turn",
			chain: func(*lifecycleQuerier) providers.AssistantProvider { return &lifecycleChain{} },
			arrange: func(q *lifecycleQuerier) {
				q.refusals = map[database.AssistantStatus]int{database.AssistantStatusWaiting: 1}
			},
			before: database.AssistantStatusRunning,
		},
		{
			name:    "an outage under the agent",
			chain:   func(q *lifecycleQuerier) providers.AssistantProvider { return &outageChain{q: q} },
			arrange: func(*lifecycleQuerier) {},
			before:  database.AssistantStatusRunning,
		},
		{
			name:         "an outage under the agent, with the caller of the Stop gone",
			chain:        func(q *lifecycleQuerier) providers.AssistantProvider { return &outageChain{q: q} },
			arrange:      func(*lifecycleQuerier) {},
			isCallerGone: true,
			before:       database.AssistantStatusRunning,
		},
		{
			name:  "an outage from the start of a first turn",
			chain: func(*lifecycleQuerier) providers.AssistantProvider { return &lifecycleChain{} },
			arrange: func(q *lifecycleQuerier) {
				q.setRow(database.AssistantStatusCreated)
				q.goesDown()
			},
			before: database.AssistantStatusCreated,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &lifecycleQuerier{}
			aw, _ := stoppableAssistant(t, q, tc.chain(q))
			tc.arrange(q)

			_ = aw.PutInput(context.Background(), "scan the host", false, nil)
			q.comesBack()
			require.Equal(t, tc.before, q.currentRow(), "the turn did not end where this case starts")

			stopCtx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			if tc.isCallerGone {
				hangUp()
			}
			require.NoError(t, aw.Stop(stopCtx))

			assert.Equal(t, database.AssistantStatusWaiting, q.currentRow(), "the composer stays locked and a second Stop has no turn to end")
			_, updated := aw.pub.(*cascadeFakePublisher).assistants()
			require.NotEmpty(t, updated)
			assert.Equal(t, database.AssistantStatusWaiting, updated[len(updated)-1].Status)

			require.NoError(t, aw.PutInput(context.Background(), "go on", false, nil))
			assert.Equal(t, database.AssistantStatusWaiting, q.currentRow())
		})
	}
}

func TestAssistant_Stop_OnlyWarnsWhileTheDatabaseIsStillDown(t *testing.T) {
	q := &lifecycleQuerier{}
	aw, warnings := stoppableAssistant(t, q, &outageChain{q: q})

	_ = aw.PutInput(context.Background(), "scan the host", false, nil)
	warnings.Reset()

	require.NoError(t, aw.Stop(context.Background()), "the turn did stop: the caller has nothing to retry")

	assert.Equal(t, database.AssistantStatusRunning, q.currentRow())
	require.NotEmpty(t, warnings.AllEntries())
	assert.Equal(t, logrus.WarnLevel, warnings.AllEntries()[0].Level)

	q.comesBack()
	require.NoError(t, aw.Stop(context.Background()))

	assert.Equal(t, database.AssistantStatusWaiting, q.currentRow(), "the next Stop finishes what the last one could not")
}

func TestAssistant_Stop_WritesNothingWhereTheRowHasNoTurnToSettle(t *testing.T) {
	for _, row := range []database.AssistantStatus{
		database.AssistantStatusWaiting, database.AssistantStatusFinished, database.AssistantStatusFailed,
	} {
		t.Run("a row that reads "+string(row), func(t *testing.T) {
			q := &lifecycleQuerier{}
			aw, _ := stoppableAssistant(t, q, &lifecycleChain{})
			q.setRow(row)

			require.NoError(t, aw.Stop(context.Background()))

			assert.Equal(t, row, q.currentRow())
			assert.Equal(t, []database.AssistantStatus{database.AssistantStatusWaiting}, q.recordedStatuses(), "the load's own write")
		})
	}
}

func TestAssistant_Stop_FailsTheRowOfAWorkerWhoseFailedStartCouldNotBeWritten(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, row := range []database.AssistantStatus{database.AssistantStatusCreated, database.AssistantStatusRunning} {
		t.Run("a row that reads "+string(row), func(t *testing.T) {
			q := &lifecycleQuerier{}
			fw := &lifecycleFlowWorker{noopFlowWorker: noopFlowWorker{flowID: 42}}
			awc := lifecycleAssistantCtx(q, &lifecycleProviders{provider: &lifecycleChain{}})
			awc.fw = fw
			assistant, err := reserveAssistant(context.Background(), awc)
			require.NoError(t, err)
			q.goesDown()

			_, err = buildAssistantWorker(context.Background(), assistant, awc)

			require.ErrorIs(t, err, errRowsRefused)
			q.comesBack()
			q.setRow(row)
			require.NotNil(t, fw.registered())

			require.NoError(t, fw.registered().Stop(context.Background()))

			assert.Equal(t, database.AssistantStatusFailed, q.currentRow(),
				"no worker takes a message: reading waiting invites one, reading running locks the composer for good")
		})
	}
}

func TestAssistant_Stop_AnswersWhileAStatementHangs(t *testing.T) {
	q := &lifecycleQuerier{}
	aw, warnings := stoppableAssistant(t, q, &lifecycleChain{})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	q.readsWith(func(database.AssistantStatus) { <-release })
	warnings.Reset()

	stopped := make(chan error, 1)
	go func() { stopped <- aw.Stop(context.Background()) }()

	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("a statement that ignores its context holds the Stop past every budget it has")
	}
	require.NotEmpty(t, warnings.AllEntries())
	assert.Equal(t, logrus.WarnLevel, warnings.AllEntries()[0].Level)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	go func() { stopped <- aw.Stop(ctx) }()

	select {
	case err := <-stopped:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(30 * time.Second):
		t.Fatal("the next Stop waits for the statement past the deadline of its caller")
	}
}

func TestAssistant_Stop_KeepsANewTurnOutUntilAHungStatementReturns(t *testing.T) {
	q := &lifecycleQuerier{}
	chain := &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})}
	aw, _ := stoppableAssistant(t, q, chain)

	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	q.readsWith(func(database.AssistantStatus) { <-hold })

	stopped := make(chan error, 1)
	go func() { stopped <- aw.Stop(context.Background()) }()

	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the Stop never answered past the statement that hangs")
	}

	answered := make(chan error, 1)
	go func() { answered <- aw.PutInput(context.Background(), "scan the host", false, nil) }()

	select {
	case <-chain.started:
		t.Fatal("a turn started while the statement of the Stop was still to land on its row")
	case <-time.After(300 * time.Millisecond):
	}

	release()
	controllerReceive(t, chain.started, "the turn to start once the statement returned")
	aw.runs.cancel()
	_ = controllerReceive(t, answered, "the message to be answered")
}

func TestAssistant_Stop_KeepsANewTurnOutWhileItSettlesTheRow(t *testing.T) {
	q := &lifecycleQuerier{}
	chain := &lifecycleChain{started: make(chan struct{}), cancelled: make(chan struct{})}
	aw, _ := stoppableAssistant(t, q, chain)

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	q.readsWith(func(database.AssistantStatus) {
		once.Do(func() {
			close(entered)
			<-release
		})
	})

	stopped := make(chan error, 1)
	go func() { stopped <- aw.Stop(context.Background()) }()
	controllerReceive(t, entered, "the Stop to read the row")

	answered := make(chan error, 1)
	go func() { answered <- aw.PutInput(context.Background(), "scan the host", false, nil) }()

	select {
	case <-chain.started:
		t.Error("a turn started on the row the Stop is still writing")
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	require.NoError(t, controllerReceive(t, stopped, "the Stop to return"))
	controllerReceive(t, chain.started, "the turn to start after the Stop")
	aw.runs.cancel()
	_ = controllerReceive(t, answered, "the message to be answered")
}

func TestAssistant_Finish_IsNotOverwrittenByAStopThatReadTheRowBeforeIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget time.Duration
		settle time.Duration
	}{
		{name: "a finish with no deadline", settle: 50 * time.Millisecond},
		{name: "a finish whose budget the settle of the stop outlives", budget: time.Second, settle: 1500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &lifecycleQuerier{}
			aw, _ := stoppableAssistant(t, q, &lifecycleChain{})
			q.setRow(database.AssistantStatusRunning)

			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			q.readsWith(func(database.AssistantStatus) {
				once.Do(func() {
					close(entered)
					<-release
				})
			})

			stopped := make(chan error, 1)
			go func() { stopped <- aw.Stop(context.Background()) }()
			controllerReceive(t, entered, "the Stop to read the row")

			ctx := context.Background()
			if tc.budget > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.budget)
				defer cancel()
			}
			finished := make(chan error, 1)
			go func() { finished <- aw.Finish(ctx) }()
			time.Sleep(tc.settle)

			close(release)
			require.NoError(t, controllerReceive(t, stopped, "the Stop to return"))
			require.NoError(t, controllerReceive(t, finished, "the Finish to return"))

			assert.Equal(t, database.AssistantStatusFinished, q.currentRow(), "the row of an ended assistant reads as if it took messages")
		})
	}
}

func TestAssistant_PutInput_RefusesAnInputWhoseAssistantIsFinishedMeanwhile(t *testing.T) {
	log := &lifecycleAssistantLog{}
	aw, err := loadRestoredAssistant(t, &lifecycleQuerier{}, database.AssistantStatusWaiting, log,
		&lifecycleChain{delay: time.Second})
	require.NoError(t, err)

	answered := make(chan error, 1)
	go func() { answered <- aw.PutInput(context.Background(), "scan the host", false, nil) }()
	require.Eventually(t, func() bool { return len(log.recorded()) > 0 }, 5*time.Second, time.Millisecond,
		"the input never reached the assistant")

	finished := make(chan error, 1)
	go func() { finished <- aw.Finish(context.Background()) }()

	assert.ErrorIs(t, controllerReceive(t, answered, "the input to be answered"), context.Canceled,
		"a caller whose assistant was finished is told it stopped instead of waiting for the chain")
	require.NoError(t, controllerReceive(t, finished, "the assistant to finish"))
}
