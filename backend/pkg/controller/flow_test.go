package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pentagi/pkg/config"
	"pentagi/pkg/database"
	"pentagi/pkg/docker"
	"pentagi/pkg/flowfiles"
	obs "pentagi/pkg/observability"
	"pentagi/pkg/providers"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/resources"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type scriptedTasks struct {
	TaskController

	tasks       []TaskWorker
	createErr   error
	createDelay time.Duration
	createGate  chan struct{}

	isCreateHeld  bool
	createEntered chan struct{}

	mx        sync.Mutex
	createCtx context.Context
	creates   atomic.Int64
}

func (c *scriptedTasks) creationContext() context.Context {
	c.mx.Lock()
	defer c.mx.Unlock()

	return c.createCtx
}

func (c *scriptedTasks) ListTasks(context.Context) []TaskWorker { return c.tasks }

func (c *scriptedTasks) CreateTask(ctx context.Context, _ string, _ FlowUpdater) (TaskWorker, error) {
	c.creates.Add(1)
	if c.isCreateHeld {
		c.mx.Lock()
		c.createCtx = ctx
		c.mx.Unlock()
		close(c.createEntered)
		<-ctx.Done()
		if c.createErr != nil {
			return nil, c.createErr
		}

		return nil, ctx.Err()
	}
	if c.createGate != nil {
		<-c.createGate
	}
	time.Sleep(c.createDelay)

	return nil, c.createErr
}

// scriptedTask is task 11: its write-up blocks until cancelled unless answer is set, and Finish reports the flow waiting.
type scriptedTask struct {
	TaskWorker

	isWaiting bool
	inputErr  error
	runErr    error
	stopErr   error
	answer    error
	updater   FlowUpdater
	running   chan struct{}
	started   chan struct{}

	runOnce    sync.Once
	reportOnce sync.Once
	mx         sync.Mutex
	err        error
	settled    atomic.Int32
}

func (t *scriptedTask) Settle(context.Context) error {
	t.settled.Add(1)

	return nil
}
func (t *scriptedTask) GetTaskID() int64                          { return 11 }
func (t *scriptedTask) GetTitle() string                          { return "scan the host" }
func (t *scriptedTask) IsCompleted() bool                         { return false }
func (t *scriptedTask) IsWaiting() bool                           { return t.isWaiting }
func (t *scriptedTask) PutInput(context.Context, string) error    { return t.inputErr }
func (t *scriptedTask) GetResult(context.Context) (string, error) { return "", nil }
func (t *scriptedTask) GetStatus(context.Context) (database.TaskStatus, error) {
	return database.TaskStatusWaiting, nil
}

func (t *scriptedTask) Finish(ctx context.Context) error {
	return t.updater.SetStatus(ctx, database.FlowStatusWaiting)
}

func (t *scriptedTask) Run(ctx context.Context) error {
	if t.running != nil {
		t.runOnce.Do(func() { close(t.running) })
	}
	if t.stopErr != nil {
		<-ctx.Done()

		return t.stopErr
	}

	return t.runErr
}

func (t *scriptedTask) Report(ctx context.Context) error {
	t.reportOnce.Do(func() { close(t.started) })
	if t.answer != nil {
		return t.answer
	}

	<-ctx.Done()

	t.mx.Lock()
	defer t.mx.Unlock()
	t.err = ctx.Err()
	if t.stopErr != nil {
		return t.stopErr
	}

	return t.err
}

func (t *scriptedTask) reportErr() error {
	t.mx.Lock()
	defer t.mx.Unlock()

	return t.err
}

func startScriptedFlowWorker(t *testing.T, tc TaskController) (*flowWorker, *createFakeQuerier) {
	t.Helper()

	return startScriptedFlowWorkerOnRow(t, tc, database.FlowStatusWaiting)
}

func startScriptedFlowWorkerOnRow(t *testing.T, tc TaskController, row database.FlowStatus) (*flowWorker, *createFakeQuerier) {
	t.Helper()

	q := &createFakeQuerier{flow: database.Flow{ID: reservedFlowID, Status: row}}
	fw := newBareFlowWorker(q, tc)
	startFlowWorker(t, fw)

	return fw, q
}

type report struct {
	message string
	result  string
	taskID  sql.NullInt64
}

func reports(q *createFakeQuerier) []report {
	var found []report
	for _, msg := range q.recordedMessages() {
		if msg.Type == database.MsglogTypeReport {
			found = append(found, report{message: msg.Message, taskID: msg.TaskID})
		}
	}
	for _, msg := range q.recordedResults() {
		if msg.Type == database.MsglogTypeReport {
			found = append(found, report{message: msg.Message, result: msg.Result, taskID: msg.TaskID})
		}
	}

	return found
}

type lifecycleFakeAssistant struct {
	AssistantWorker

	id        int64
	finishErr error
	finishes  int
}

func (a *lifecycleFakeAssistant) GetAssistantID() int64 { return a.id }

func (a *lifecycleFakeAssistant) Finish(context.Context) error {
	a.finishes++

	return a.finishErr
}

func TestFlow_AddAssistant_RefusesAFinishedFlow(t *testing.T) {
	t.Parallel()

	fw := newFinishableWorker(
		&finishFakeQuerier{flow: database.Flow{ID: 42, Status: database.FlowStatusWaiting}},
		&callerFakeExecutor{},
	)
	require.NoError(t, fw.Finish(context.Background()))

	assert.ErrorIs(t, fw.AddAssistant(context.Background(), &lifecycleFakeAssistant{id: 5}), ErrFlowAlreadyStopped)
	assert.Empty(t, fw.ListAssistants(context.Background()),
		"nothing would ever finish an assistant added to a finished flow")
}

func TestFlow_Finish_LeavesTheFlowRecordedFinished(t *testing.T) {
	t.Parallel()

	sandboxErr := errors.New("docker is down")

	for _, tc := range []struct {
		name         string
		releaseErr   error
		openTask     bool
		wantStatuses []database.FlowStatus
	}{
		{
			name:         "a sandbox that cannot be released",
			releaseErr:   sandboxErr,
			wantStatuses: []database.FlowStatus{database.FlowStatusFinished},
		},
		{
			name:         "a last task that reports the flow waiting",
			openTask:     true,
			wantStatuses: []database.FlowStatus{database.FlowStatusWaiting, database.FlowStatusFinished},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			q := &finishFakeQuerier{flow: database.Flow{ID: 42, Status: database.FlowStatusRunning}}
			ex := &callerFakeExecutor{err: tc.releaseErr}
			fw := newFinishableWorker(q, ex)
			if tc.openTask {
				fw.tc = &scriptedTasks{tasks: []TaskWorker{&scriptedTask{updater: fw}}}
			}

			err := fw.Finish(context.Background())

			if tc.releaseErr != nil {
				assert.ErrorIs(t, err, tc.releaseErr, "the caller still learns the sandbox was left behind")
			} else {
				assert.NoError(t, err)
			}
			assert.True(t, ex.released)
			statuses := make([]database.FlowStatus, 0, len(q.flowStatus))
			for _, update := range q.flowStatus {
				statuses = append(statuses, update.Status)
			}
			assert.Equal(t, tc.wantStatuses, statuses,
				"a flow closed before its tasks would be reopened by their back propagation")
		})
	}
}

func TestFlow_Finish_LetsOneFailureLeaveTheRestToClose(t *testing.T) {
	stuck := errors.New("the row is locked")

	for _, tc := range []struct {
		name         string
		taskErr      error
		refused      string
		assistantErr error
		wantErr      error
		wantNamed    []string
	}{
		{name: "a task that cannot be closed", taskErr: stuck, wantErr: stuck, wantNamed: []string{"task 11"}},
		{
			name: "a flow that cannot be recorded finished", refused: "UpdateFlowStatus:finished",
			wantErr: errRowsRefused, wantNamed: []string{"flow 42 status"},
		},
		{
			name: "assistants that cannot be finished", assistantErr: stuck,
			wantErr: stuck, wantNamed: []string{"assistant 5", "assistant 6"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB()
			if tc.refused != "" {
				db.refuses(tc.refused)
			}
			first, second := &completedTask{id: 11, finishErr: tc.taskErr}, &completedTask{id: 12}
			fw := newBareFlowWorker(db, &scriptedTasks{tasks: []TaskWorker{first, second}})
			sandbox := &callerFakeExecutor{}
			fw.flowCtx.Executor = sandbox
			assistants := []*lifecycleFakeAssistant{{id: 5, finishErr: tc.assistantErr}, {id: 6, finishErr: tc.assistantErr}}
			fw.aws[5], fw.aws[6] = assistants[0], assistants[1]

			err := fw.Finish(context.Background())

			require.ErrorIs(t, err, tc.wantErr, "the caller still learns what was left behind")
			for _, named := range tc.wantNamed {
				assert.ErrorContains(t, err, named, "the caller is not told everything that was left behind")
			}
			assert.Equal(t, []int{1, 1}, []int{first.finishes, second.finishes}, "a task of the finished flow was left open")
			assert.Equal(t, 1, db.count("UpdateFlowStatus:finished"), "the flow was not recorded finished")
			assert.Equal(t, []int{1, 1}, []int{assistants[0].finishes, assistants[1].finishes},
				"an assistant of the finished flow was left running")
			assert.Equal(t, 1, sandbox.releases, "the sandbox of the finished flow was left behind")
		})
	}
}

func TestFlow_Finish_ClosesTheRowsOnceTheSettleOfAStopHasLanded(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	db := newRunRowsDB(31)
	db.goesDownAt = "UpdateSubtaskStatus:waiting"
	run := startRunOfRealSubtasks(t, db, &agentFakeProvider{performErr: errRowsRefused}, false)
	run.fw.flowCtx.Executor = &callerFakeExecutor{}

	require.NoError(t, run.fw.PutInput(context.Background(), "scan the host", nil, nil))
	awaitStatement(t, db, "UpdateFlowStatus:waiting", 1)
	db.comesBack()

	settling, hold := make(chan struct{}), make(chan struct{})
	land := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(land)
	var once sync.Once
	db.holds(func(_ context.Context, name string) {
		if name == "UpdateSubtaskStatus:waiting" {
			once.Do(func() {
				close(settling)
				<-hold
			})
		}
	})

	stopped := make(chan error, 1)
	go func() { stopped <- run.fw.Stop(context.Background()) }()
	controllerReceive(t, settling, "the Stop to settle the subtask")

	budget, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- run.fw.Finish(budget) }()

	var finishErr error
	select {
	case finishErr = <-finished:
		land()
	case <-time.After(1500 * time.Millisecond):
		land()
		finishErr = controllerReceive(t, finished, "the Finish to return")
	}
	require.NoError(t, finishErr, "the wait for the settle was taken out of the budget of what closes the flow")
	require.NoError(t, controllerReceive(t, stopped, "the Stop to return"))

	assert.Equal(t, runRows{flow: "finished", task: "finished", subtasks: map[int64]database.SubtaskStatus{31: "finished"}},
		db.snapshot(), "the settle of the Stop landed on the rows of a finished flow")
}

func TestFlow_Finish_ClosesTheRowsHoweverLongItsWorkerTakesToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := newRunRowsDB()
		open := &completedTask{id: 11}
		fw := newBareFlowWorker(db, &scriptedTasks{tasks: []TaskWorker{open}})
		sandbox := &callerFakeExecutor{}
		fw.flowCtx.Executor = sandbox
		fw.wg.Add(1)
		go func() {
			defer fw.wg.Done()
			<-fw.ctx.Done()
			time.Sleep(90 * time.Second)
		}()

		budget, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		finished := make(chan error, 1)
		go func() { finished <- fw.Finish(budget) }()

		require.NoError(t, controllerReceiveWithin(t, finished, time.Hour, "the Finish to return"))
		assert.Equal(t, 1, open.finishes, "a task of the finished flow was left open")
		assert.Equal(t, database.FlowStatus("finished"), db.snapshot().flow, "the flow was not recorded finished")
		assert.True(t, sandbox.released, "the sandbox of the finished flow was left behind")
	})
}

func TestFlow_Finish_LetsThroughAStopOfTheFlowItsAssistantMakes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		isMadeAtClose bool
	}{
		{name: "while the finish closes the rows", isMadeAtClose: true},
		{name: "once the finish waits for the turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB()
			fw := newBareFlowWorker(db, &scriptedTasks{})
			sandbox := &callerFakeExecutor{}
			fw.flowCtx.Executor = sandbox

			closing := make(chan struct{})
			reachClose := sync.OnceFunc(func() { close(closing) })
			db.holds(func(_ context.Context, name string) {
				if name == "UpdateFlowStatus:finished" {
					reachClose()
				}
			})

			row := &lifecycleQuerier{}
			stopped := make(chan error, 1)
			fw.aws[5] = startAssistantTurn(5, row, func(ctx context.Context) {
				if tc.isMadeAtClose {
					<-closing
				} else {
					<-ctx.Done()
				}
				stopped <- fw.Stop(ctx)
				<-ctx.Done()
			})

			finished := make(chan error, 1)
			go func() { finished <- fw.Finish(context.Background()) }()

			require.NoError(t, controllerReceive(t, finished, "the Finish to return past the Stop its assistant makes"))
			require.NoError(t, controllerReceive(t, stopped, "the Stop of the assistant to return"))
			assert.Equal(t, database.FlowStatus("finished"), db.snapshot().flow, "the flow was not recorded finished")
			assert.Equal(t, database.AssistantStatus("finished"), row.currentRow(),
				"the assistant of the finished flow reads as open")
			assert.Equal(t, 1, sandbox.releases, "the sandbox of the finished flow was not released exactly once")
		})
	}
}

func TestFlow_Finish_KeepsAStopOutWhileTheFlowIsRecordedFinished(t *testing.T) {
	db := newRunRowsDB()
	fw := newBareFlowWorker(db, &scriptedTasks{})
	fw.flowCtx.Executor = &callerFakeExecutor{}

	recording, hold := make(chan struct{}), make(chan struct{})
	land := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(land)
	var once sync.Once
	db.holds(func(_ context.Context, name string) {
		if name == "UpdateFlowStatus:finished" {
			once.Do(func() {
				close(recording)
				<-hold
			})
		}
	})

	finished := make(chan error, 1)
	go func() { finished <- fw.Finish(context.Background()) }()
	controllerReceive(t, recording, "the Finish to record the flow finished")

	stopped := make(chan error, 1)
	go func() { stopped <- fw.Stop(context.Background()) }()

	select {
	case <-stopped:
		t.Error("a Stop went through the rows while the Finish was still recording the flow finished")
	case <-time.After(300 * time.Millisecond):
	}

	land()
	require.NoError(t, controllerReceive(t, finished, "the Finish to return"))
	if !t.Failed() {
		require.NoError(t, controllerReceive(t, stopped, "the Stop to return"))
	}
}

type notingExecutor struct {
	callerFakeExecutor

	note func(event string)
}

func (e *notingExecutor) Release(ctx context.Context) error {
	e.note("the sandbox is released")

	return e.callerFakeExecutor.Release(ctx)
}

func TestFlow_Finish_ReleasesTheSandboxOnlyAfterItsWorkerAndEveryTurnHaveEnded(t *testing.T) {
	var (
		mx     sync.Mutex
		events []string
	)
	note := func(event string) {
		mx.Lock()
		defer mx.Unlock()

		events = append(events, event)
	}

	fw := newBareFlowWorker(newRunRowsDB(), &scriptedTasks{})
	fw.flowCtx.Executor = &notingExecutor{note: note}
	fw.wg.Add(1)
	go func() {
		defer fw.wg.Done()
		<-fw.ctx.Done()
		note("the worker ends")
	}()
	turn := func(ctx context.Context) {
		<-ctx.Done()
		note("a turn ends")
	}
	fw.aws[5] = startAssistantTurn(5, &lifecycleQuerier{}, turn)
	fw.aws[6] = startAssistantTurn(6, &lifecycleQuerier{}, turn)

	finished := make(chan error, 1)
	go func() { finished <- fw.Finish(context.Background()) }()
	require.NoError(t, controllerReceive(t, finished, "the Finish to return"))

	mx.Lock()
	defer mx.Unlock()
	assert.Equal(t, []string{"the worker ends", "a turn ends", "a turn ends", "the sandbox is released"}, events,
		"the sandbox was released under a worker or an assistant still using it")
}

func TestFlow_Finish_ReleasesTheSandboxAfterATurnThatOutlivedTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fw := newBareFlowWorker(newRunRowsDB(), &scriptedTasks{})
		sandbox := &callerFakeExecutor{}
		fw.flowCtx.Executor = sandbox
		row := &lifecycleQuerier{}
		fw.aws[5] = startAssistantTurn(5, row, func(ctx context.Context) {
			<-ctx.Done()
			time.Sleep(6 * time.Minute)
		})

		budget, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		finished := make(chan error, 1)
		go func() { finished <- fw.Finish(budget) }()

		require.NoError(t, controllerReceiveWithin(t, finished, time.Hour, "the Finish to return"))
		assert.Equal(t, 1, sandbox.releases, "the sandbox of the finished flow was not released exactly once")
		assert.True(t, sandbox.released, "the sandbox was released on a budget the turn had spent")
		assert.Equal(t, database.AssistantStatus("finished"), row.currentRow(),
			"the assistant of the finished flow reads as open")
	})
}

func TestFlow_Finish_CancelsEveryAssistantBeforeItWaitsForOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fw := newBareFlowWorker(newRunRowsDB(), &scriptedTasks{})
		fw.flowCtx.Executor = &callerFakeExecutor{}
		hold := make(chan struct{})
		turn := func(context.Context) { <-hold }
		first, second := startAssistantTurn(5, &lifecycleQuerier{}, turn), startAssistantTurn(6, &lifecycleQuerier{}, turn)
		fw.aws[5], fw.aws[6] = first, second

		finished := make(chan error, 1)
		go func() { finished <- fw.Finish(context.Background()) }()
		synctest.Wait()

		assert.ErrorIs(t, first.ctx.Err(), context.Canceled, "an assistant went on while another did not end its turn")
		assert.ErrorIs(t, second.ctx.Err(), context.Canceled, "an assistant went on while another did not end its turn")

		close(hold)
		require.NoError(t, controllerReceive(t, finished, "the Finish to return"))
	})
}

func TestFlow_DeleteAssistant_DeletesTheRowAfterATurnThatOutlivedItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		row := &lifecycleQuerier{}
		fw := newBareFlowWorker(row, &scriptedTasks{})
		fw.aws[5] = startAssistantTurn(5, row, func(ctx context.Context) {
			<-ctx.Done()
			time.Sleep(45 * time.Second)
		})

		request, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		deleted := make(chan error, 1)
		go func() { deleted <- fw.DeleteAssistant(request, 5) }()

		require.NoError(t, controllerReceiveWithin(t, deleted, time.Hour, "the delete to return"))
		assert.Equal(t, []database.AssistantStatus{"finished"}, row.recordedStatuses(),
			"the assistant was deleted without being recorded finished")
		assert.Equal(t, []int64{5}, row.deletedRows(), "the row of the deleted assistant was left behind")
		assert.Empty(t, fw.ListAssistants(context.Background()), "the deleted assistant is still served")
	})
}

func TestFlow_DeleteAssistant_HasItsDeadlineAfterTheWaitForAnotherCall(t *testing.T) {
	row := &lifecycleQuerier{}
	fw := newBareFlowWorker(row, &scriptedTasks{})

	fw.awsMX.Lock()
	request, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	deleted := make(chan error, 1)
	go func() { deleted <- fw.DeleteAssistant(request, 5) }()
	time.Sleep(1500 * time.Millisecond)
	fw.awsMX.Unlock()

	assert.NoError(t, controllerReceive(t, deleted, "the delete to return"))
	assert.Equal(t, []int64{5}, row.deletedRows(),
		"the wait for the other call was taken out of the deadline of the statement that deletes the row")
}

type lateInputFakeProvider struct {
	provider.Provider
}

func (p *lateInputFakeProvider) Name() provider.ProviderName { return provider.ProviderName("late") }
func (p *lateInputFakeProvider) Type() provider.ProviderType { return provider.ProviderOpenAI }

type lateInputFakeFlowProvider struct {
	providers.FlowProvider

	switches atomic.Int64
}

func (p *lateInputFakeFlowProvider) SetProvider(context.Context, provider.Provider) (bool, string, error) {
	p.switches.Add(1)

	return false, "", nil
}

func TestFlow_PutInput_RefusesInputAfterTheFlowFinished(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	flowProvider := &lateInputFakeFlowProvider{}
	flowCtx := &FlowContext{DB: &createFakeQuerier{}, FlowID: 7, Provider: flowProvider}
	fw := &flowWorker{
		wg:      &sync.WaitGroup{},
		ctx:     ctx,
		cancel:  cancel,
		input:   make(chan flowInput),
		tc:      NewTaskController(flowCtx),
		flowCtx: flowCtx,
		logger:  logrus.WithField("flow_id", flowCtx.FlowID),
	}
	fw.wg.Add(1)
	go fw.worker()

	finished := make(chan error, 1)
	go func() { finished <- fw.finish() }()
	require.NoError(t, controllerReceive(t, finished, "finish to stop the worker"))

	for range 200 {
		require.NotPanics(t, func() {
			err := fw.PutInput(context.Background(), "late input", &lateInputFakeProvider{}, nil)
			assert.ErrorIs(t, err, context.Canceled)
		}, "an assistant's submit_flow_input can still hold the worker the user just finished")
	}
	assert.Zero(t, flowProvider.switches.Load(), "a finished flow does not have its provider switched by a late input")
}

func TestFlow_ReportFailure_TellsExactlyOneOfCallerAndMessageLog(t *testing.T) {
	notFound := errors.New("API returned unexpected status code: 404: The model `grok-4.7-latest` does not exist")
	onTask := sql.NullInt64{Int64: 11, Valid: true}

	for _, tc := range []struct {
		name       string
		tasks      *scriptedTasks
		input      string
		wantErr    string
		wantReport string
		wantTaskID sql.NullInt64
		wantResult string
	}{
		{
			name:       "a task that cannot start after the input was taken",
			tasks:      &scriptedTasks{createErr: notFound, createGate: make(chan struct{})},
			input:      "scan 10.0.0.5",
			wantReport: "does not exist",
			wantResult: "scan 10.0.0.5",
		},
		{
			name:       "a task that fails while running",
			tasks:      &scriptedTasks{tasks: []TaskWorker{&scriptedTask{isWaiting: true, runErr: errors.New("agent chain: 404")}}},
			input:      "go on",
			wantReport: "404",
			wantTaskID: onTask,
		},
		{
			name:       "a task that cannot resume after loading",
			tasks:      &scriptedTasks{tasks: []TaskWorker{&scriptedTask{runErr: errors.New("provider is gone")}}},
			wantReport: "provider is gone",
			wantTaskID: onTask,
		},
		{
			name:  "a task creation the user stopped",
			tasks: &scriptedTasks{createErr: context.Canceled},
			input: "scan 10.0.0.5",
		},
		{
			name: "an input the waiting task refuses",
			tasks: &scriptedTasks{tasks: []TaskWorker{
				&scriptedTask{isWaiting: true, inputErr: errors.New("subtask input rejected")},
			}},
			input:   "go on",
			wantErr: "subtask input rejected",
		},
		{
			name:    "a task that cannot start at once",
			tasks:   &scriptedTasks{createErr: notFound, createDelay: 50 * time.Millisecond},
			input:   "scan 10.0.0.5",
			wantErr: "does not exist",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fw, q := startScriptedFlowWorker(t, tc.tasks)

			if tc.input != "" {
				err := fw.PutInput(t.Context(), tc.input, nil, nil)
				if tc.wantErr == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tc.wantErr, "the caller shows this one itself")
				}
				if tc.tasks.createGate != nil {
					close(tc.tasks.createGate)
				}
			}

			require.Eventually(t, func() bool {
				statuses := q.recordedStatuses()
				return len(statuses) > 0 && statuses[len(statuses)-1] == database.FlowStatusWaiting
			}, 5*time.Second, 10*time.Millisecond, "the flow goes back to waiting for input")

			if tc.wantReport == "" {
				assert.Never(t, func() bool { return len(reports(q)) > 0 }, 200*time.Millisecond, 10*time.Millisecond)

				return
			}
			require.Eventually(t, func() bool { return len(reports(q)) == 1 }, 5*time.Second, 10*time.Millisecond)
			found := reports(q)[0]
			assert.Contains(t, found.message, tc.wantReport)
			assert.Equal(t, tc.wantTaskID, found.taskID, "the report hangs on the task row when there is one")
			assert.Equal(t, tc.wantResult, found.result, "without a task row the input is kept for the user")
		})
	}
}

// The write-up reaches the flow through the status its task writes.
func TestFlow_SetStatus_KeepsAFinishedFlowFinished(t *testing.T) {
	fw, q := startScriptedFlowWorker(t, &scriptedTasks{})

	require.NoError(t, fw.SetStatus(t.Context(), database.FlowStatusFinished))

	tw := &taskWorker{
		mx:      &sync.RWMutex{},
		updater: fw,
		taskCtx: &TaskContext{
			TaskID:      11,
			FlowContext: FlowContext{DB: q, FlowID: reservedFlowID, Publisher: &cascadeFakePublisher{}},
		},
	}
	require.NoError(t, tw.SetStatus(t.Context(), database.TaskStatusFinished))

	assert.Equal(t, []database.FlowStatus{database.FlowStatusFinished}, q.recordedStatuses(),
		"a finished flow reading waiting lists as open while every input to it is refused")
}

func TestFlow_Stop_TakesARunThatAnswersWithAnErrorOfItsOwnAsStopped(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	statementCancelled := errors.New("pq: canceling statement due to user request")

	t.Run("a task", func(t *testing.T) {
		task := &scriptedTask{isWaiting: true, stopErr: statementCancelled, running: make(chan struct{})}
		fw, q := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})
		require.NoError(t, fw.PutInput(t.Context(), "scan the host", nil, nil))
		controllerReceive(t, task.running, "the task to run")

		require.NoError(t, fw.Stop(context.Background()))

		assert.Never(t, func() bool { return len(reports(q)) > 0 }, 200*time.Millisecond, 10*time.Millisecond)
	})

	t.Run("a write-up", func(t *testing.T) {
		task := &scriptedTask{isWaiting: true, stopErr: statementCancelled, started: make(chan struct{})}
		fw, q := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})
		require.NoError(t, fw.Report(t.Context(), 0))
		controllerReceive(t, task.started, "the write-up to start")

		require.NoError(t, fw.Stop(context.Background()))

		assert.Never(t, func() bool { return len(reports(q)) > 0 }, 200*time.Millisecond, 10*time.Millisecond)
	})
}

func TestFlow_Stop_EndsAWriteUpInFlight(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	task := &scriptedTask{isWaiting: true, started: make(chan struct{})}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

	require.NoError(t, fw.Report(t.Context(), 0))
	controllerReceive(t, task.started, "the write-up to start")

	stopped := make(chan error, 1)
	go func() { stopped <- fw.Stop(context.Background()) }()

	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("Stop waited out its task timeout on a write-up it cannot interrupt")
	}
	assert.ErrorIs(t, task.reportErr(), context.Canceled)
}

// A flow accepts input during a write-up, and that input starts a task of its own.
func TestFlow_RunReport_KeepsAWriteUpInFlightWhenInputArrives(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	task := &scriptedTask{isWaiting: true, started: make(chan struct{}), running: make(chan struct{})}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

	require.NoError(t, fw.Report(t.Context(), 0))
	controllerReceive(t, task.started, "the write-up to start")

	require.NoError(t, fw.PutInput(t.Context(), "keep going", nil, nil))
	controllerReceive(t, task.running, "the input to reach the task")

	assert.Never(t, func() bool { return task.reportErr() != nil }, time.Second, 20*time.Millisecond,
		"the write-up cannot be re-derived once the flow is finished")
}

func TestFlow_RunReport_TellsTheMessageLogWhyAWriteUpFailed(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct {
		name       string
		answer     error
		budget     time.Duration
		wantReport string
	}{
		{name: "a write-up that outlives its allowance", budget: 50 * time.Millisecond, wantReport: "deadline exceeded"},
		{
			name:       "a write-up whose retry outlives its allowance",
			answer:     errors.New("chain: 529 overloaded"),
			budget:     200 * time.Millisecond,
			wantReport: "529 overloaded",
		},
		{name: "a write-up the task refuses as already done", answer: fmt.Errorf("%w: task 11", ErrTaskAlreadyCompleted)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &scriptedTask{isWaiting: true, started: make(chan struct{}), answer: tc.answer}
			fw, q := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

			require.NoError(t, fw.Report(t.Context(), tc.budget))
			controllerReceive(t, task.started, "the write-up to start")

			if tc.wantReport == "" {
				assert.Never(t, func() bool { return len(reports(q)) > 0 }, time.Second, 20*time.Millisecond,
					"the door answers a refusal to the caller, so it is no fault of the flow")

				return
			}
			require.Eventually(t, func() bool { return len(reports(q)) == 1 }, 10*time.Second, 10*time.Millisecond)
			assert.Contains(t, reports(q)[0].message, tc.wantReport)
			assert.Equal(t, int64(11), reports(q)[0].taskID.Int64, "the message belongs to the task it was asked about")
		})
	}
}

type completedTask struct {
	TaskWorker

	id        int64
	done      bool
	finishErr error
	finishes  int
}

func (t *completedTask) GetTaskID() int64  { return t.id }
func (t *completedTask) IsCompleted() bool { return t.done }

func (t *completedTask) Finish(context.Context) error {
	t.finishes++

	return t.finishErr
}

func TestFlow_ReportableTask_PicksTheLastOpenTask(t *testing.T) {
	t.Parallel()

	open := func(id int64) TaskWorker { return &completedTask{id: id} }
	done := func(id int64) TaskWorker { return &completedTask{id: id, done: true} }

	for _, tc := range []struct {
		name  string
		tasks []TaskWorker
		want  int64
	}{
		{name: "the last of the open tasks", tasks: []TaskWorker{open(1), done(2), open(3), done(4)}, want: 3},
		{name: "no tasks at all"},
		{name: "only finished tasks", tasks: []TaskWorker{done(1), done(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := reportableTask(tc.tasks)
			if tc.want == 0 {
				assert.Nil(t, got)

				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tc.want, got.GetTaskID(), "the one an operator means is the one they were just watching")
		})
	}
}

func TestFlow_ReportAllowance_FallsBackToTheDefaultWithoutABudget(t *testing.T) {
	t.Parallel()

	for budget, want := range map[time.Duration]time.Duration{
		0:                30 * time.Minute,
		-1:               30 * time.Minute,
		90 * time.Second: 90 * time.Second,
	} {
		assert.Equal(t, want, reportAllowance(budget), "budget %v", budget)
	}
}

func TestFlow_Report_RefusesAFlowWithNothingOpen(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{})

	assert.ErrorIs(t, fw.Report(context.Background(), 0), ErrNothingToReport)
}

// sandboxFakeDocker ignores the context because the real sweep detaches from its caller itself.
type sandboxFakeDocker struct {
	docker.DockerClient

	mx      sync.Mutex
	killErr error
	killed  []string
	onSweep func()
}

func (d *sandboxFakeDocker) KillFlowCommands(_ context.Context, containerID string) error {
	d.mx.Lock()
	d.killed = append(d.killed, containerID)
	onSweep, killErr := d.onSweep, d.killErr
	d.mx.Unlock()

	if onSweep != nil {
		onSweep()
	}

	return killErr
}

func (d *sandboxFakeDocker) sweeps() []string {
	d.mx.Lock()
	defer d.mx.Unlock()

	return append([]string(nil), d.killed...)
}

func newStoppableWorker(dkr docker.DockerClient) *flowWorker {
	flowCtx := &FlowContext{FlowID: 42, DB: &createFakeQuerier{flow: database.Flow{ID: 42, Status: database.FlowStatusWaiting}}}

	return &flowWorker{
		tc:      NewTaskController(flowCtx),
		cfg:     &config.Config{},
		docker:  dkr,
		flowCtx: flowCtx,
		logger:  logrus.WithField("component", "test"),
	}
}

func TestFlow_Stop_EndsTheCommandsLeftRunningInTheSandbox(t *testing.T) {
	for _, tc := range []struct {
		name       string
		callerGone bool
		killErr    error
	}{
		{name: "with the caller waiting"},
		{name: "after the caller has gone", callerGone: true},
		{name: "when the sandbox cannot be swept", killErr: errors.New("docker is down")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dkr := &sandboxFakeDocker{killErr: tc.killErr}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.callerGone {
				cancel()
			}

			require.NoError(t, newStoppableWorker(dkr).Stop(ctx), "a sandbox that cannot be swept does not keep the flow running")
			assert.Equal(t, []string{"pentagi-terminal-42", "pentagi-terminal-42"}, dkr.sweeps(),
				"cancelling only detaches this side of a container exec: the command inside keeps running")
		})
	}
}

func TestFlow_Stop_SweepsTheSandboxAgainOnceItsTasksHaveStopped(t *testing.T) {
	dkr := &sandboxFakeDocker{}
	fw := newStoppableWorker(dkr)

	var (
		tasksStopped atomic.Bool
		afterTasks   []bool
		release      sync.Once
	)
	released := make(chan struct{})
	dkr.onSweep = func() {
		afterTasks = append(afterTasks, tasksStopped.Load())
		release.Do(func() { close(released) })
	}

	_, endRun := fw.taskRuns.start(context.Background())
	go func() {
		<-released
		tasksStopped.Store(true)
		endRun()
	}()

	require.NoError(t, fw.Stop(context.Background()))

	assert.Equal(t, []bool{false, true}, afterTasks,
		"a command the flow launched while it was stopping outlived the stop")
}

func TestFlow_Stop_EndsATaskWhoseFlowIsStillBeingSetRunning(t *testing.T) {
	tasks := &scriptedTasks{isCreateHeld: true, createEntered: make(chan struct{})}
	fw, q := startScriptedFlowWorker(t, tasks)
	gate := make(chan struct{})
	q.mx.Lock()
	q.runningGate = gate
	q.mx.Unlock()

	require.NoError(t, fw.PutInput(context.Background(), "scan 10.0.0.5", nil, nil),
		"the worker took the input and answers once its one-second wait is over")
	stopped := make(chan error, 1)
	go func() { stopped <- fw.Stop(context.Background()) }()
	time.Sleep(200 * time.Millisecond)
	close(gate)
	controllerReceive(t, tasks.createEntered, "the task to be created")

	assert.Eventually(t, func() bool { return tasks.creationContext().Err() != nil }, 5*time.Second,
		10*time.Millisecond, "a stop that came while the flow was set running let its task be created and run")
	require.NoError(t, controllerReceive(t, stopped, "the stop to return"))
}

type heldInputTask struct {
	scriptedTask

	entered chan struct{}
	release chan struct{}
	runCtx  chan context.Context
}

func (t *heldInputTask) PutInput(context.Context, string) error {
	close(t.entered)
	<-t.release

	return nil
}

func (t *heldInputTask) Run(ctx context.Context) error {
	t.runCtx <- ctx
	<-ctx.Done()

	return ctx.Err()
}

func TestFlow_Stop_EndsARunResumedByAMessageStillBeingWritten(t *testing.T) {
	task := &heldInputTask{
		scriptedTask: scriptedTask{isWaiting: true},
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
		runCtx:       make(chan context.Context, 1),
	}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

	go func() { _ = fw.PutInput(context.Background(), "skip port 22", nil, nil) }()
	controllerReceive(t, task.entered, "the worker to write the message")

	stopped := make(chan error, 1)
	go func() { stopped <- fw.Stop(context.Background()) }()
	time.Sleep(200 * time.Millisecond)
	close(task.release)

	runCtx := controllerReceive(t, task.runCtx, "the resumed run")
	assert.Eventually(t, func() bool { return runCtx.Err() != nil }, 5*time.Second, 10*time.Millisecond,
		"a stop that came while the message was written let the resumed run go on")
	require.NoError(t, controllerReceive(t, stopped, "the stop to return"))
}

func TestFlow_PutInput_ReadsRunningWhileTheResumedRunWorks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		subtasks []int64
	}{
		{"it writes the report", nil},
		{"it prepares the next agent", []int64{31}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &agentFakeProvider{modelGate: make(chan struct{}), modelEntered: make(chan struct{})}
			tw := newTaskOfRealSubtasks(newRunRowsDB(tc.subtasks...), provider, nil)
			tw.waiting = true
			fw, q := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{tw}})
			tw.updater = fw

			require.NoError(t, fw.PutInput(context.Background(), "skip port 22", nil, nil))
			controllerReceive(t, provider.modelEntered, "the resumed run to reach the model")

			assert.Contains(t, q.recordedStatuses(), database.FlowStatusRunning,
				"the flow reads waiting while the run spends the model, and Stop is not offered")
			require.NoError(t, fw.Stop(context.Background()))
		})
	}
}

func TestFlow_Worker_TakesARowOffRunningWhenNoRunContinues(t *testing.T) {
	const (
		running = database.FlowStatusRunning
		waiting = database.FlowStatusWaiting
		created = database.FlowStatusCreated
	)
	refused := errors.New("the generator answered 503")

	for _, tc := range []struct {
		name  string
		row   database.FlowStatus
		tasks []TaskWorker
		want  []database.FlowStatus
	}{
		{
			name:  "a restart cut off a run resumed before its first subtask",
			row:   running,
			tasks: []TaskWorker{&scriptedTask{isWaiting: true}},
			want:  []database.FlowStatus{waiting, running},
		},
		{
			name: "a restart cut off the creation of a task",
			row:  running,
			want: []database.FlowStatus{waiting, running, waiting},
		},
		{
			name:  "a task goes on and the row is its own",
			row:   running,
			tasks: []TaskWorker{&scriptedTask{}},
			want:  []database.FlowStatus{running, waiting},
		},
		{
			name:  "a waiting row needs nothing",
			row:   waiting,
			tasks: []TaskWorker{&scriptedTask{isWaiting: true}},
			want:  []database.FlowStatus{running},
		},
		{
			name: "a flow being created is left to its creation",
			row:  created,
			want: []database.FlowStatus{running, waiting},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fw, q := startScriptedFlowWorkerOnRow(t, &scriptedTasks{tasks: tc.tasks, createErr: refused}, tc.row)

			_ = fw.PutInput(context.Background(), "skip port 22", nil, nil)

			assert.Eventually(t, func() bool { return slices.Equal(tc.want, q.recordedStatuses()) },
				5*time.Second, 10*time.Millisecond, "the row reads running with no run behind it: the composer stays disabled")
			assert.Equal(t, tc.want, q.recordedStatuses())
		})
	}
}

type runOfRealSubtasks struct {
	fw       *flowWorker
	tw       *taskWorker
	tasks    *scriptedTasks
	pub      *cascadeFakePublisher
	warnings *logtest.Hook
}

func startRunOfRealSubtasks(t *testing.T, db *runRowsDB, provider *agentFakeProvider, isOpen bool) *runOfRealSubtasks {
	t.Helper()

	logger, warnings := logtest.NewNullLogger()
	tasks := &scriptedTasks{createErr: errors.New("the message opened a second task")}
	fw := newBareFlowWorker(db, tasks)
	fw.logger = logger.WithField("flow_id", reservedFlowID)
	tw := newTaskOfRealSubtasks(db, provider, fw)
	tw.waiting = !isOpen
	tasks.tasks = []TaskWorker{tw}
	startFlowWorker(t, fw)

	return &runOfRealSubtasks{fw: fw, tw: tw, tasks: tasks, pub: fw.flowCtx.Publisher.(*cascadeFakePublisher), warnings: warnings}
}

func awaitStatement(t *testing.T, db *runRowsDB, name string, times int) {
	t.Helper()

	require.Eventually(t, func() bool { return db.count(name) >= times }, 5*time.Second, time.Millisecond,
		"%s was not reached %d times: %v", name, times, db.recordedStatements())
}

func TestFlow_Stop_LeavesWaitingWhatTheDatabaseLeftBehindARun(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	const (
		flowRunning = database.FlowStatusRunning
		flowWaiting = database.FlowStatusWaiting
		taskRunning = database.TaskStatusRunning
		taskWaiting = database.TaskStatusWaiting
		created     = database.SubtaskStatusCreated
		running     = database.SubtaskStatusRunning
		waiting     = database.SubtaskStatusWaiting
		finished    = database.SubtaskStatusFinished
	)
	type subtasks = map[int64]database.SubtaskStatus

	for _, tc := range []struct {
		name          string
		arrange       func(*runRowsDB, *agentFakeProvider)
		isOpen        bool
		isCallerGone  bool
		flowWrites    int
		beforeStop    func(*runRowsDB)
		before        runRows
		after         runRows
		wantPerformed []int64
	}{
		{
			name: "an outage under the agent",
			arrange: func(db *runRowsDB, p *agentFakeProvider) {
				p.performErr = errRowsRefused
				db.goesDownAt = "UpdateSubtaskStatus:waiting"
			},
			flowWrites:    1,
			before:        runRows{flowRunning, taskRunning, subtasks{31: running, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{31: waiting, 32: created}},
			wantPerformed: []int64{31, 32},
		},
		{
			name: "an outage under the agent, with the caller of the Stop gone",
			arrange: func(db *runRowsDB, p *agentFakeProvider) {
				p.performErr = errRowsRefused
				db.goesDownAt = "UpdateSubtaskStatus:waiting"
			},
			isCallerGone:  true,
			flowWrites:    1,
			before:        runRows{flowRunning, taskRunning, subtasks{31: running, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{31: waiting, 32: created}},
			wantPerformed: []int64{31, 32},
		},
		{
			name: "an outage as the plan is refined",
			arrange: func(db *runRowsDB, p *agentFakeProvider) {
				p.onRefine = func() error {
					db.goesDown()

					return errRowsRefused
				}
			},
			flowWrites:    1,
			before:        runRows{flowRunning, taskRunning, subtasks{31: finished, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{31: finished, 32: created}},
			wantPerformed: []int64{31, 32},
		},
		{
			name: "an outage as the next agent starts on a task that read waiting",
			arrange: func(db *runRowsDB, _ *agentFakeProvider) {
				db.goesDownAt = "UpdateSubtaskStatus:running"
			},
			flowWrites:    1,
			before:        runRows{flowRunning, taskWaiting, subtasks{31: created, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{31: created, 32: created}},
			wantPerformed: []int64{31, 32},
		},
		{
			name: "an outage as a task a restart left open picks its next agent",
			arrange: func(db *runRowsDB, _ *agentFakeProvider) {
				db.rows.flow, db.rows.task = flowRunning, taskRunning
				db.goesDownAt = "UpdateSubtaskStatus:running"
			},
			isOpen:        true,
			flowWrites:    1,
			before:        runRows{flowRunning, taskRunning, subtasks{31: created, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{31: created, 32: created}},
			wantPerformed: []int64{31, 32},
		},
		{
			name: "a subtask a refused write left running under a task that reads waiting",
			arrange: func(db *runRowsDB, p *agentFakeProvider) {
				p.performErr = errRowsRefused
				db.refusals["UpdateSubtaskStatus:waiting"] = 2
			},
			flowWrites:    2,
			before:        runRows{flowWaiting, taskWaiting, subtasks{31: running, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{31: waiting, 32: created}},
			wantPerformed: []int64{31, 32},
		},
		{
			name: "a subtask whose row is gone",
			arrange: func(db *runRowsDB, _ *agentFakeProvider) {
				db.goesDownAt = "UpdateSubtaskStatus:running"
			},
			flowWrites: 1,
			beforeStop: func(db *runRowsDB) {
				db.mx.Lock()
				defer db.mx.Unlock()

				delete(db.rows.subtasks, 31)
			},
			before:        runRows{flowRunning, taskWaiting, subtasks{31: created, 32: created}},
			after:         runRows{flowWaiting, taskWaiting, subtasks{32: created}},
			wantPerformed: []int64{32},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB(31, 32)
			provider := &agentFakeProvider{}
			tc.arrange(db, provider)
			run := startRunOfRealSubtasks(t, db, provider, tc.isOpen)

			if !tc.isOpen {
				require.NoError(t, run.fw.PutInput(context.Background(), "scan the host", nil, nil))
			}
			awaitStatement(t, db, "UpdateFlowStatus:waiting", tc.flowWrites)
			db.comesBack()
			require.Equal(t, tc.before, db.snapshot(), "the run did not end where this case starts")
			if tc.beforeStop != nil {
				tc.beforeStop(db)
			}

			stopCtx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			if tc.isCallerGone {
				hangUp()
			}
			require.NoError(t, run.fw.Stop(stopCtx))

			require.Equal(t, tc.after, db.snapshot(), "the composer stays locked and a second Stop has no run to end")
			assert.True(t, run.tw.IsWaiting(), "a task that does not read waiting turns the next message into a second task")
			assert.Equal(t, flowWaiting, run.pub.lastFlowUpdate())

			require.NoError(t, run.fw.PutInput(context.Background(), "skip port 22", nil, nil))
			require.Eventually(t, run.tw.IsCompleted, 5*time.Second, time.Millisecond, "the task did not go on to its report")

			performed, chains := provider.recordedRun()
			assert.Equal(t, tc.wantPerformed, performed)
			assert.Contains(t, slices.Concat(slices.Collect(maps.Values(chains))...), "skip port 22")
			assert.Zero(t, run.tasks.creates.Load(), "the message opened a second task beside the open one")
			assert.Equal(t, flowWaiting, db.snapshot().flow)
		})
	}
}

func TestFlow_PutInput_GoesOnWithATaskARunLeftReadingRunning(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	db := newRunRowsDB(31, 32)
	db.goesDownAt = "UpdateSubtaskStatus:waiting"
	run := startRunOfRealSubtasks(t, db, &agentFakeProvider{performErr: errRowsRefused}, false)

	require.NoError(t, run.fw.PutInput(context.Background(), "scan the host", nil, nil))
	awaitStatement(t, db, "UpdateFlowStatus:waiting", 1)
	db.comesBack()
	require.False(t, run.tw.IsWaiting())

	require.NoError(t, run.fw.PutInput(context.Background(), "go on", nil, nil),
		"the message opened a second task beside the one reading running")
	require.Eventually(t, func() bool { return db.count("UpdateSubtaskStatus:running") >= 2 }, 5*time.Second, time.Millisecond,
		"the message did not go on with the task")
}

func TestFlow_PutInput_LeavesATaskARunIsBehind(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	task := &scriptedTask{isWaiting: true}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})
	_, endRun := fw.taskRuns.start(context.Background())
	defer endRun()

	require.NoError(t, fw.PutInput(context.Background(), "go on", nil, nil))

	assert.Zero(t, task.settled.Load(), "a task with a run in flight reads running because it is running")
}

func TestFlow_PutInput_SettlesOnlyOnceItHoldsTheSlotOfARun(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	task := &scriptedTask{isWaiting: true}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

	fw.taskMX.Lock()
	answered := make(chan error, 1)
	go func() { answered <- fw.PutInput(context.Background(), "go on", nil, nil) }()

	time.Sleep(100 * time.Millisecond)
	assert.Zero(t, task.settled.Load(), "it settled while a report held the slot on its way to a run")
	fw.taskMX.Unlock()

	require.NoError(t, controllerReceive(t, answered, "the message to be answered"))
	assert.EqualValues(t, 1, task.settled.Load())
}

// hungSettleTask reads waiting once a settle returns; the first one hangs past its context until hold closes.
type hungSettleTask struct {
	scriptedTask

	overdue chan struct{}
	hold    chan struct{}
	resumed chan struct{}
	waiting atomic.Bool
}

func (t *hungSettleTask) IsWaiting() bool { return t.waiting.Load() }

func (t *hungSettleTask) PutInput(context.Context, string) error {
	select {
	case t.resumed <- struct{}{}:
	default:
	}

	return nil
}

func (t *hungSettleTask) Settle(ctx context.Context) error {
	if t.settled.Add(1) == 1 {
		<-ctx.Done()
		close(t.overdue)
		<-t.hold
	}
	t.waiting.Store(true)

	return nil
}

func TestFlow_PutInput_KeepsARunOutUntilAHungSettleReturns(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct {
		name      string
		isWaiting bool
	}{
		{name: "a task already waiting", isWaiting: true},
		{name: "a task the settle leaves waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &hungSettleTask{overdue: make(chan struct{}), hold: make(chan struct{}), resumed: make(chan struct{}, 1)}
			task.waiting.Store(tc.isWaiting)
			tasks := &scriptedTasks{tasks: []TaskWorker{task}, createErr: errors.New("the message opened a second task")}
			fw, _ := startScriptedFlowWorker(t, tasks)
			release := sync.OnceFunc(func() { close(task.hold) })
			t.Cleanup(release)

			answered := make(chan error, 1)
			go func() { answered <- fw.PutInput(context.Background(), "go on", nil, nil) }()
			require.NoError(t, controllerReceive(t, answered, "the message to be answered"))

			select {
			case <-task.overdue:
			case <-time.After(30 * time.Second):
				t.Fatal("the context of the settle that hangs never ended")
			}

			select {
			case <-task.resumed:
				t.Fatal("a run started while the settle of the message was still to land on its rows")
			case <-time.After(300 * time.Millisecond):
			}

			release()
			controllerReceive(t, task.resumed, "the message to go on with the task once the settle returned")
			assert.Zero(t, tasks.creates.Load(), "the message opened a second task beside the one the settle left waiting")
		})
	}
}

func TestFlow_PutInput_TakesAPlanStoppedWithAnErrorOfItsOwnAsStopped(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	tasks := &scriptedTasks{
		createErr:     errors.New("pq: canceling statement due to user request"),
		isCreateHeld:  true,
		createEntered: make(chan struct{}),
	}
	fw, q := startScriptedFlowWorker(t, tasks)

	answered := make(chan error, 1)
	go func() { answered <- fw.PutInput(context.Background(), "scan 10.0.0.5", nil, nil) }()
	controllerReceive(t, tasks.createEntered, "the plan to start")

	require.NoError(t, fw.Stop(context.Background()))

	require.NoError(t, controllerReceive(t, answered, "the message to be answered"))
	assert.Never(t, func() bool { return len(reports(q)) > 0 }, 200*time.Millisecond, 10*time.Millisecond,
		"a stop is not a task that could not start")
}

func TestFlow_Stop_KeepsTheFlowRunningUntilItsTaskIsSettled(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	stuck := runRows{database.FlowStatusRunning, database.TaskStatusRunning, map[int64]database.SubtaskStatus{
		31: database.SubtaskStatusRunning, 32: database.SubtaskStatusCreated,
	}}

	for _, tc := range []struct {
		name string
		fail func(*runRowsDB)
		want runRows
	}{
		{name: "a database still down", fail: (*runRowsDB).goesDown, want: stuck},
		{name: "a subtask row that cannot be read", fail: func(db *runRowsDB) { db.refuses("GetSubtask") }, want: stuck},
		{
			name: "a subtask row that cannot be written",
			fail: func(db *runRowsDB) { db.refuses("UpdateSubtaskStatus:waiting") },
			want: stuck,
		},
		{
			name: "a task row that cannot be written",
			fail: func(db *runRowsDB) { db.refuses("UpdateTaskStatus:waiting") },
			want: runRows{database.FlowStatusRunning, database.TaskStatusRunning, map[int64]database.SubtaskStatus{
				31: database.SubtaskStatusWaiting, 32: database.SubtaskStatusCreated,
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB(31, 32)
			db.goesDownAt = "UpdateSubtaskStatus:waiting"
			run := startRunOfRealSubtasks(t, db, &agentFakeProvider{performErr: errRowsRefused}, false)

			require.NoError(t, run.fw.PutInput(context.Background(), "scan the host", nil, nil))
			awaitStatement(t, db, "UpdateFlowStatus:waiting", 1)
			db.comesBack()
			tc.fail(db)
			run.warnings.Reset()

			require.NoError(t, run.fw.Stop(context.Background()), "the run did stop: the caller has nothing to retry")

			assert.Equal(t, tc.want, db.snapshot(), "a flow reading waiting over an open task opens a second task on the next message")
			assert.False(t, run.tw.IsWaiting())
			require.NotEmpty(t, run.warnings.AllEntries())
			assert.Equal(t, logrus.WarnLevel, run.warnings.AllEntries()[0].Level)

			db.comesBack()
			require.NoError(t, run.fw.Stop(context.Background()))

			assert.Equal(t, runRows{database.FlowStatusWaiting, database.TaskStatusWaiting, map[int64]database.SubtaskStatus{
				31: database.SubtaskStatusWaiting, 32: database.SubtaskStatusCreated,
			}}, db.snapshot(), "the next Stop finishes what the last one could not")
			assert.True(t, run.tw.IsWaiting())
		})
	}
}

func TestFlow_Stop_LeavesWaitingAFlowAWriteUpClosedOnARefusedWrite(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	db := newRunRowsDB(31)
	db.refuses("UpdateFlowStatus:waiting")
	run := startRunOfRealSubtasks(t, db, &agentFakeProvider{}, false)
	awaitStatement(t, db, "GetUserFlow", 1)

	require.NoError(t, run.fw.Report(context.Background(), 0))
	require.Eventually(t, run.tw.IsCompleted, 5*time.Second, time.Millisecond, "the write-up did not close the task")
	require.Equal(t, database.FlowStatusRunning, db.snapshot().flow)

	require.NoError(t, run.fw.Stop(context.Background()))

	assert.Equal(t, database.FlowStatusWaiting, db.snapshot().flow, "nothing else takes this row off running")
	assert.Equal(t, database.FlowStatusWaiting, run.pub.lastFlowUpdate())
}

func TestFlow_Stop_LeavesTheNextMessageToATaskWhoseWriteUpItHitAtTheStart(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct{ name, statement string }{
		{"a stop as its subtasks are read", "GetTaskSubtasks"},
		{"a stop as the flow is set running", "UpdateFlowStatus:running"},
		{"a stop as the containers of the flow are read", "GetFlowContainers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB(31)
			provider := &agentFakeProvider{}
			run := startRunOfRealSubtasks(t, db, provider, false)
			awaitStatement(t, db, "GetUserFlow", 1)

			stopped := make(chan error, 1)
			var once sync.Once
			db.holds(func(ctx context.Context, name string) {
				if name == tc.statement {
					once.Do(func() {
						go func() { stopped <- run.fw.Stop(context.Background()) }()
						select {
						case <-ctx.Done():
						case <-time.After(10 * time.Second):
							t.Error("the Stop did not reach the write-up")
						}
					})
				}
			})

			require.NoError(t, run.fw.Report(context.Background(), 0))
			require.NoError(t, controllerReceive(t, stopped, "the Stop to return"))

			assert.Equal(t, database.TaskStatusWaiting, db.snapshot().task)
			assert.Equal(t, database.FlowStatusWaiting, db.snapshot().flow)

			require.NoError(t, run.fw.PutInput(context.Background(), "skip port 22", nil, nil))
			require.Eventually(t, run.tw.IsCompleted, 5*time.Second, time.Millisecond, "the task did not go on")

			performed, _ := provider.recordedRun()
			assert.Equal(t, []int64{31}, performed)
			assert.Zero(t, run.tasks.creates.Load(), "the message opened a second task beside the open one")
		})
	}
}

func TestFlow_Stop_SettlesOnlyARowThatReadsAsGoingOn(t *testing.T) {
	t.Run("a task at rest", func(t *testing.T) {
		db := newRunRowsDB(31)
		run := startRunOfRealSubtasks(t, db, &agentFakeProvider{}, false)
		awaitStatement(t, db, "GetUserFlow", 1)

		require.NoError(t, run.fw.Stop(context.Background()))

		assert.Equal(t, []string{"GetUserFlow", "GetUserFlow"}, db.recordedStatements(), "the worker's own read and the Stop's")
		assert.Empty(t, run.pub.lastFlowUpdate())
	})

	for _, tc := range []struct {
		row  database.FlowStatus
		want []database.FlowStatus
	}{
		{row: database.FlowStatusCreated, want: []database.FlowStatus{database.FlowStatusWaiting}},
		{row: database.FlowStatusWaiting},
		{row: database.FlowStatusFinished},
		{row: database.FlowStatusFailed},
	} {
		t.Run("a flow that reads "+string(tc.row), func(t *testing.T) {
			fw, q := startScriptedFlowWorkerOnRow(t, &scriptedTasks{}, tc.row)

			require.NoError(t, fw.Stop(context.Background()))

			assert.Equal(t, tc.want, q.recordedStatuses())
		})
	}
}

func TestFlow_Stop_AnswersWhileAStatementHangs(t *testing.T) {
	db := newRunRowsDB()
	run := startRunOfRealSubtasks(t, db, &agentFakeProvider{}, false)
	awaitStatement(t, db, "GetUserFlow", 1)

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	db.holds(func(_ context.Context, name string) {
		if name == "GetUserFlow" {
			<-release
		}
	})
	run.warnings.Reset()

	stopped := make(chan error, 1)
	go func() { stopped <- run.fw.Stop(context.Background()) }()

	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("a statement that ignores its context holds the Stop, and with it the lifecycle of the flow")
	}
	require.NotEmpty(t, run.warnings.AllEntries())
	assert.Equal(t, logrus.WarnLevel, run.warnings.AllEntries()[0].Level)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	go func() { stopped <- run.fw.Stop(ctx) }()

	select {
	case err := <-stopped:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(30 * time.Second):
		t.Fatal("the next Stop waits for the statement past the deadline of its caller")
	}
}

func TestFlow_Stop_GoesThroughOnAnEndedContextWhileTheSlotIsFree(t *testing.T) {
	fw := newBareFlowWorker(newRunRowsDB(), &scriptedTasks{})
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	// Either case of the select may take a free lock on an ended context, so one call proves half of it.
	for range 64 {
		require.NoError(t, fw.Stop(ended), "the Stop an assistant makes as its turn is cancelled is refused")
	}
}

func TestFlow_Stop_KeepsARunOutUntilAHungStatementReturns(t *testing.T) {
	db := newRunRowsDB(31)
	run := startRunOfRealSubtasks(t, db, &agentFakeProvider{}, false)
	awaitStatement(t, db, "GetUserFlow", 1)

	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	db.holds(func(_ context.Context, name string) {
		if name == "GetUserFlow" {
			<-hold
		}
	})

	stopped := make(chan error, 1)
	go func() { stopped <- run.fw.Stop(context.Background()) }()

	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the Stop never answered past the statement that hangs")
	}
	seen := len(db.recordedStatements())

	answered := make(chan error, 1)
	go func() { answered <- run.fw.PutInput(context.Background(), "scan the host", nil, nil) }()

	assert.Never(t, func() bool { return len(db.recordedStatements()) > seen }, 300*time.Millisecond, 5*time.Millisecond,
		"a run started while the statement of the Stop was still to land on its rows")

	release()
	require.NoError(t, controllerReceive(t, answered, "the message to be answered"))
	require.Eventually(t, run.tw.IsCompleted, 5*time.Second, time.Millisecond, "the message did not run once the statement returned")
}

func TestFlow_Stop_KeepsANewRunOutWhileItSettlesTheRows(t *testing.T) {
	db := newRunRowsDB(31)
	run := startRunOfRealSubtasks(t, db, &agentFakeProvider{}, false)
	awaitStatement(t, db, "GetUserFlow", 1)

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	db.holds(func(_ context.Context, name string) {
		if name == "GetUserFlow" {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	})
	seen := len(db.recordedStatements())

	stopped := make(chan error, 1)
	go func() { stopped <- run.fw.Stop(context.Background()) }()
	controllerReceive(t, entered, "the Stop to read the row")

	answered := make(chan error, 1)
	go func() { answered <- run.fw.PutInput(context.Background(), "scan the host", nil, nil) }()

	assert.Never(t, func() bool { return len(db.recordedStatements()) > seen }, 200*time.Millisecond, 5*time.Millisecond,
		"a run started on rows the Stop is still writing")

	close(release)
	require.NoError(t, controllerReceive(t, stopped, "the Stop to return"))
	require.NoError(t, controllerReceive(t, answered, "the message to be answered"))
	require.Eventually(t, run.tw.IsCompleted, 5*time.Second, time.Millisecond, "the message did not run after the Stop")
}

func TestFlow_PutInput_SaysWhetherTheInputWasAccepted(t *testing.T) {
	// A caller that cannot tell "never started" from "still running" either
	// duplicates the action by retrying or drops it by not retrying.
	newWorker := func(ctx context.Context, cancel context.CancelFunc) *flowWorker {
		flowCtx := &FlowContext{FlowID: 7, Provider: &lateInputFakeFlowProvider{}}

		return &flowWorker{
			wg:      &sync.WaitGroup{},
			ctx:     ctx,
			cancel:  cancel,
			input:   make(chan flowInput),
			tc:      NewTaskController(flowCtx),
			flowCtx: flowCtx,
			logger:  logrus.WithField("flow_id", flowCtx.FlowID),
		}
	}

	t.Run("nobody takes the input", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fw := newWorker(ctx, cancel)

		callerCtx, callerCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer callerCancel()

		err := fw.PutInput(callerCtx, "scan the host", &lateInputFakeProvider{}, nil)
		assert.ErrorIs(t, err, ErrInputNotAccepted, "the worker never took it, so retrying is safe")
		assert.NotErrorIs(t, err, ErrInputAccepted)
	})

	t.Run("the worker takes it and the caller gives up first", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fw := newWorker(ctx, cancel)

		taken := make(chan struct{})
		go func() {
			<-fw.input
			close(taken)
		}()

		callerCtx, callerCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer callerCancel()

		err := fw.PutInput(callerCtx, "scan the host", &lateInputFakeProvider{}, nil)
		controllerReceive(t, taken, "the worker to take the input")
		assert.ErrorIs(t, err, ErrInputAccepted, "the work is running, so retrying would duplicate it")
		assert.NotErrorIs(t, err, ErrInputNotAccepted)
	})

	t.Run("the worker takes it and is simply slower than flowInputTimeout", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fw := newWorker(ctx, cancel)

		taken := make(chan struct{})
		go func() {
			<-fw.input
			close(taken)
		}()

		err := fw.PutInput(context.Background(), "scan the host", &lateInputFakeProvider{}, nil)
		controllerReceive(t, taken, "the worker to take the input")
		assert.NoError(t, err, "a slow worker is the ordinary case and has always been quiet")
	})
}

func newResourcesFlowWorker(t *testing.T, sandbox docker.DockerClient) (*flowWorker, *cascadeFakePublisher, string) {
	t.Helper()

	dataDir := t.TempDir()
	require.NoError(t, os.MkdirAll(resources.ResourcesDir(dataDir), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(resources.ResourcesDir(dataDir), "hash-a.blob"), []byte("alpha"), 0o644))
	publisher := &cascadeFakePublisher{}
	ctx, cancel := context.WithCancel(context.Background())
	fw := &flowWorker{
		ctx:     ctx,
		cancel:  cancel,
		cfg:     &config.Config{DataDir: dataDir},
		docker:  sandbox,
		input:   make(chan flowInput),
		flowCtx: &FlowContext{FlowID: 3, Publisher: publisher},
		logger:  logrus.WithField("component", "test"),
	}
	t.Cleanup(func() {
		cancel()
		controllerReceive(t, fw.pushes.idle(), "the pushes to end")
	})

	return fw, publisher, dataDir
}

func resourceNamed(name string) database.UserResource {
	return database.UserResource{Hash: "hash-a", Path: name, Name: name}
}

func TestFlow_PutResources_ReachesTheSandboxPastTheEndOfItsCaller(t *testing.T) {
	sandbox := &pushRecordingDocker{}
	fw, publisher, dataDir := newResourcesFlowWorker(t, sandbox)
	gone, hangUp := context.WithCancel(t.Context())
	hangUp()

	require.NoError(t, fw.PutResources(gone, []database.UserResource{resourceNamed("passwords.txt")}))

	controllerReceive(t, fw.pushes.idle(), "the push to end")
	assert.FileExists(t, filepath.Join(flowfiles.FlowResourcesDir(dataDir, 3), "passwords.txt"))
	assert.Equal(t, []string{"resources/passwords.txt"}, sandbox.pushedFiles(),
		"a copy that outlived its caller never reaches the agent's sandbox")
	assert.Equal(t, []string{"resources/passwords.txt"}, publisher.addedFiles())
}

func TestFlow_PutResources_AnnouncesWhatWasCopiedBeforeAFailure(t *testing.T) {
	sandbox := &pushRecordingDocker{}
	fw, publisher, _ := newResourcesFlowWorker(t, sandbox)

	err := fw.PutResources(t.Context(), []database.UserResource{
		resourceNamed("passwords.txt"),
		{Hash: "hash-gone", Path: "notes.txt", Name: "notes.txt"},
	})

	require.ErrorContains(t, err, "failed to copy resource 'notes.txt'")
	assert.Equal(t, []string{"resources/passwords.txt"}, sandbox.pushedFiles())
	assert.Equal(t, []string{"resources/passwords.txt"}, publisher.addedFiles())
}

func TestFlow_PutResources_WaitsForThePushOfAResourceAlreadyOnDisk(t *testing.T) {
	sandbox := &pushRecordingDocker{held: make(chan struct{})}
	fw, _, _ := newResourcesFlowWorker(t, sandbox)
	attached := []database.UserResource{resourceNamed("passwords.txt")}
	gone, hangUp := context.WithCancel(t.Context())
	hangUp()
	require.NoError(t, fw.PutResources(gone, attached))

	answered := make(chan error, 1)
	go func() { answered <- fw.PutResources(t.Context(), attached) }()

	select {
	case <-answered:
		t.Error("the agent would start before the file reached its sandbox")
	case <-time.After(100 * time.Millisecond):
	}
	close(sandbox.held)

	require.NoError(t, controllerReceive(t, answered, "the second attachment to be answered"))
	assert.Equal(t, []string{"resources/passwords.txt"}, sandbox.pushedFiles())
}

func TestFlow_PutResources_AnnouncesAPushItsBoundEnded(t *testing.T) {
	bound := ResourcesPushTimeout
	t.Cleanup(func() { ResourcesPushTimeout = bound })
	ResourcesPushTimeout = 50 * time.Millisecond

	sandbox := &pushRecordingDocker{held: make(chan struct{})}
	fw, publisher, _ := newResourcesFlowWorker(t, sandbox)

	require.NoError(t, fw.PutResources(t.Context(), []database.UserResource{resourceNamed("passwords.txt")}))

	assert.Empty(t, sandbox.pushedFiles())
	assert.Equal(t, []string{"resources/passwords.txt"}, publisher.addedFiles(),
		"the file is on the flow, and a repeated message would not announce it")
}

func TestFlow_PutInput_RefusesAMessageWhoseCallerLeftDuringThePush(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	sandbox := &pushRecordingDocker{}
	fw, _, _ := newResourcesFlowWorker(t, sandbox)
	taken := make(chan flowInput, 32)
	go func() {
		for {
			select {
			case <-fw.ctx.Done():
				return
			case input := <-fw.input:
				taken <- input
			}
		}
	}()

	for i := range cap(taken) {
		gone, hangUp := context.WithCancel(t.Context())
		hangUp()

		err := fw.PutInput(gone, "use the file", nil, []database.UserResource{resourceNamed(fmt.Sprintf("file-%d.txt", i))})

		require.ErrorIs(t, err, ErrInputNotAccepted)
	}

	assert.Empty(t, taken, "a caller told the message was refused must not see it run")
	require.Eventually(t, func() bool { return len(sandbox.pushedFiles()) == cap(taken) }, 5*time.Second, time.Millisecond)
}

type commandKillingDocker struct {
	docker.DockerClient
	kill func()
}

func (d commandKillingDocker) KillFlowCommands(context.Context, string) error {
	d.kill()
	return nil
}

type unwindingTask struct {
	scriptedTask

	entered chan struct{}
	runs    atomic.Int64
}

func (t *unwindingTask) PutInput(context.Context, string) error { return nil }

func (t *unwindingTask) Run(ctx context.Context) error {
	if t.runs.Add(1)%2 == 0 {
		return nil
	}

	t.entered <- struct{}{}
	<-ctx.Done()
	time.Sleep(300 * time.Microsecond)

	return ctx.Err()
}

func (t *unwindingTask) Report(context.Context) error { return ErrTaskAlreadyCompleted }

type displacedTask struct {
	scriptedTask

	first   chan struct{}
	second  chan context.Context
	report  chan struct{}
	release chan struct{}
	runs    atomic.Int64
}

func (t *displacedTask) PutInput(context.Context, string) error { return nil }

func (t *displacedTask) Run(ctx context.Context) error {
	if t.runs.Add(1)%2 == 1 {
		t.first <- struct{}{}
		<-ctx.Done()
		time.Sleep(300 * time.Microsecond)

		return ctx.Err()
	}

	t.second <- ctx
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.release:
		return nil
	}
}

func (t *displacedTask) Report(ctx context.Context) error {
	t.report <- struct{}{}
	<-ctx.Done()

	return ctx.Err()
}

func TestFlow_RunReport_WaitsForTheRunItDisplaces(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	task := &scriptedTask{isWaiting: true, started: make(chan struct{}), answer: ErrTaskAlreadyCompleted}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})
	_, endRun := fw.taskRuns.start(context.Background())

	require.NoError(t, fw.Report(context.Background(), time.Minute))

	select {
	case <-task.started:
		t.Error("the write-up started while the run it displaces was still unwinding")
	case <-time.After(200 * time.Millisecond):
	}

	endRun()
	controllerReceive(t, task.started, "the write-up")
	fw.waitForReports()
}

func TestFlow_Stop_ReachesARunThatStartedWhileAReportWaited(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for range 50 {
		task := &displacedTask{
			scriptedTask: scriptedTask{isWaiting: true},
			first:        make(chan struct{}, 1),
			second:       make(chan context.Context, 1),
			report:       make(chan struct{}, 1),
			release:      make(chan struct{}),
		}
		fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

		var inputs sync.WaitGroup
		inputs.Add(2)
		go func() {
			defer inputs.Done()
			_ = fw.PutInput(context.Background(), "first", nil, nil)
		}()
		controllerReceive(t, task.first, "the first run")

		go func() {
			defer inputs.Done()
			_ = fw.PutInput(context.Background(), "second", nil, nil)
		}()
		time.Sleep(200 * time.Microsecond)
		require.NoError(t, fw.Report(context.Background(), time.Minute))

		secondRun := controllerReceive(t, task.second, "the second run")
		controllerReceive(t, task.report, "the report")

		stopped := make(chan error, 1)
		go func() { stopped <- fw.Stop(context.Background()) }()

		select {
		case <-secondRun.Done():
		case <-time.After(5 * time.Second):
			t.Error("the Stop did not reach a run that started while a report waited for its slot")
		}

		close(task.release)
		require.NoError(t, controllerReceive(t, stopped, "the stop"))
		inputs.Wait()
		fw.waitForReports()
	}
}

func TestFlow_Report_SurvivesARunStartingAsTheOneItWaitsForEnds(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct {
		name  string
		start func(*flowWorker, *unwindingTask, *sync.WaitGroup)
	}{
		{"a message waits for the worker", func(fw *flowWorker, _ *unwindingTask, answers *sync.WaitGroup) {
			answers.Add(1)
			go func() {
				defer answers.Done()
				_ = fw.PutInput(context.Background(), "second", nil, nil)
			}()
			time.Sleep(50 * time.Microsecond)
			_ = fw.Report(context.Background(), time.Second)
		}},
		{"a second report takes the slot", func(fw *flowWorker, task *unwindingTask, _ *sync.WaitGroup) {
			task.runs.Add(1)
			_ = fw.Report(context.Background(), time.Second)
			_ = fw.Report(context.Background(), time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &unwindingTask{scriptedTask: scriptedTask{isWaiting: true}, entered: make(chan struct{}, 1)}
			fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})

			for range 200 {
				var answers sync.WaitGroup
				answers.Add(1)
				go func() {
					defer answers.Done()
					_ = fw.PutInput(context.Background(), "first", nil, nil)
				}()
				controllerReceive(t, task.entered, "the first run")

				tc.start(fw, task, &answers)

				answers.Wait()
				fw.reportWG.Wait()
			}
		})
	}
}

func TestFlow_RunGroup_Idle_ClosesWhenTheLastRunEnds(t *testing.T) {
	isClosed := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}

	var group runGroup
	assert.True(t, isClosed(group.idle()), "no run was ever counted")

	_, endFirst := group.start(context.Background())
	_, endSecond := group.start(context.Background())
	waiter := group.idle()
	endFirst()
	assert.False(t, isClosed(waiter), "one of the two runs is still in flight")

	endSecond()
	assert.True(t, isClosed(waiter))
	assert.True(t, isClosed(group.idle()))

	_, endThird := group.start(context.Background())
	assert.True(t, isClosed(waiter), "a run started later holds the waiter of the earlier ones")
	assert.False(t, isClosed(group.idle()))
	endThird()
}

func TestFlow_RunGroup_Cancel_ReachesEveryRunInFlight(t *testing.T) {
	var group runGroup

	first, endFirst := group.start(context.Background())
	second, endSecond := group.start(context.Background())
	ended, endEnded := group.start(context.Background())
	endEnded()
	require.Error(t, ended.Err(), "a run that ended has its context released")

	group.cancel()

	assert.Error(t, first.Err())
	assert.Error(t, second.Err())

	third, endThird := group.start(context.Background())
	assert.NoError(t, third.Err(), "a run that starts after the cancel is not cancelled by it")

	endFirst()
	endSecond()
	endThird()
}

func TestFlow_RunReport_DoesNotStartAfterAStopMadeWhileItWaits(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	task := &scriptedTask{isWaiting: true, started: make(chan struct{}), answer: ErrTaskAlreadyCompleted}
	fw, _ := startScriptedFlowWorker(t, &scriptedTasks{tasks: []TaskWorker{task}})
	var unwound sync.Once
	_, endRun := fw.taskRuns.start(context.Background())
	fw.cfg = &config.Config{}
	fw.docker = commandKillingDocker{kill: func() { unwound.Do(endRun) }}

	require.NoError(t, fw.Report(t.Context(), 0))
	require.NoError(t, fw.Stop(t.Context()))

	drained := make(chan struct{})
	go func() {
		fw.reportWG.Wait()
		close(drained)
	}()
	controllerReceive(t, drained, "the report to settle")

	select {
	case <-task.started:
		t.Fatal("a write-up asked for before a Stop started after it")
	default:
	}
}

func TestFlow_Finish_WaitsForAWorkerThatTakesTheTaskLockOnItsWayOut(t *testing.T) {
	fw := newBareFlowWorker(newRunRowsDB(), &scriptedTasks{})
	fw.flowCtx.Executor = &callerFakeExecutor{}
	fw.wg.Add(1)
	go func() {
		defer fw.wg.Done()
		<-fw.ctx.Done()
		fw.settleIfIdle()
	}()

	finished := make(chan error, 1)
	go func() { finished <- fw.Finish(context.Background()) }()

	require.NoError(t, controllerReceive(t, finished, "the Finish to return past a worker that settles on its way out"))
}
