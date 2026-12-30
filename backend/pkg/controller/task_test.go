package controller

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"

	"pentagi/pkg/database"
	"pentagi/pkg/providers"
	"pentagi/pkg/tools"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTask_NewTaskWorker_ClosesATaskThatCannotStart(t *testing.T) {
	newContext := func(q *generatorFakeQuerier, provider generatorFakeProvider) (*FlowContext, *cascadeFakePublisher) {
		pub := &cascadeFakePublisher{}

		return &FlowContext{
			DB:        q,
			UserID:    3,
			FlowID:    7,
			Provider:  provider,
			Publisher: pub,
			MsgLog:    generatorFakeMsgLog{},
		}, pub
	}
	failed := []database.UpdateTaskStatusParams{{Status: database.TaskStatusFailed, ID: 5}}

	t.Run("a refused generator marks the task failed and records why", func(t *testing.T) {
		refused := errors.New("vendor refused the prompt")
		q := &generatorFakeQuerier{}
		flowCtx, pub := newContext(q, generatorFakeProvider{err: refused})

		_, err := NewTaskWorker(context.Background(), flowCtx, "input", nil)

		require.ErrorIs(t, err, refused)
		assert.Equal(t, failed, q.taskStatus, "the task is not left in the created status")
		require.Len(t, q.failedResults, 1)
		assert.Contains(t, q.failedResults[0], "vendor refused the prompt")
		require.Len(t, pub.taskUpdated, 1)
		assert.Equal(t, database.TaskStatusFailed, pub.taskUpdated[0].Status)
		assert.Contains(t, pub.taskUpdated[0].Result, "vendor refused the prompt")
	})

	t.Run("a refused input log marks the task failed", func(t *testing.T) {
		unwritable := errors.New("msglog is unwritable")
		q := &generatorFakeQuerier{}
		flowCtx, pub := newContext(q, generatorFakeProvider{})
		flowCtx.MsgLog = generatorFakeMsgLog{err: unwritable}

		_, err := NewTaskWorker(context.Background(), flowCtx, "input", nil)

		require.ErrorIs(t, err, unwritable)
		assert.Equal(t, failed, q.taskStatus)
		assert.Len(t, pub.taskUpdated, 1)
	})

	t.Run("an unreadable subtask list marks the task failed", func(t *testing.T) {
		unreadable := errors.New("subtasks are unreadable")
		q := &generatorFakeQuerier{subtasksErr: unreadable}
		flowCtx, pub := newContext(q, generatorFakeProvider{plan: []tools.SubtaskInfo{{Title: "scan"}}})

		_, err := NewTaskWorker(context.Background(), flowCtx, "input", nil)

		require.ErrorIs(t, err, unreadable)
		assert.Equal(t, failed, q.taskStatus)
		assert.Len(t, pub.taskUpdated, 1)
	})

	t.Run("a generator that stops part way publishes the subtasks it committed", func(t *testing.T) {
		q := &generatorFakeQuerier{subtaskLimit: 2}
		flowCtx, pub := newContext(q, generatorFakeProvider{plan: []tools.SubtaskInfo{{Title: "a"}, {Title: "b"}, {Title: "c"}}})

		_, err := NewTaskWorker(context.Background(), flowCtx, "input", nil)

		require.ErrorContains(t, err, "subtask row rejected")
		require.Len(t, pub.taskSubtasks, 1)
		assert.Len(t, pub.taskSubtasks[0], 2, "the client sees the subtasks the database holds")
	})

	t.Run("a generator stopped by its user closes the task without failing it", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		q := &generatorFakeQuerier{}
		flowCtx, pub := newContext(q, generatorFakeProvider{cancel: cancel})

		_, err := NewTaskWorker(ctx, flowCtx, "input", nil)

		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []database.UpdateTaskStatusParams{{Status: database.TaskStatusFinished, ID: 5}}, q.taskStatus,
			"a task left created never loads again, and stopping a flow is not a task failure")
		assert.Len(t, pub.taskUpdated, 1)
	})

	t.Run("a generator stopped by its user closes the task whatever its client answers", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		q := &generatorFakeQuerier{}
		flowCtx, pub := newContext(q, generatorFakeProvider{cancel: cancel, err: errors.New("request cancelled")})

		_, err := NewTaskWorker(ctx, flowCtx, "input", nil)

		require.ErrorContains(t, err, "request cancelled")
		assert.Equal(t, []database.UpdateTaskStatusParams{{Status: database.TaskStatusFinished, ID: 5}}, q.taskStatus)
		assert.Empty(t, q.failedResults)
		assert.Len(t, pub.taskUpdated, 1)
	})

	t.Run("a generator whose call was cancelled closes the task with the run still alive", func(t *testing.T) {
		q := &generatorFakeQuerier{}
		flowCtx, pub := newContext(q, generatorFakeProvider{err: context.Canceled})

		_, err := NewTaskWorker(context.Background(), flowCtx, "input", nil)

		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []database.UpdateTaskStatusParams{{Status: database.TaskStatusFinished, ID: 5}}, q.taskStatus)
		assert.Empty(t, q.failedResults)
		assert.Len(t, pub.taskUpdated, 1)
	})
}

func TestTask_Report_RefusesACompletedTaskWithASentinel(t *testing.T) {
	t.Parallel()

	tw := &taskWorker{
		mx:        &sync.RWMutex{},
		completed: true,
		taskCtx:   &TaskContext{TaskID: 42},
	}

	// Every other field is nil, so a guard that fired after touching one would panic.
	assert.ErrorIs(t, tw.Report(context.Background()), ErrTaskAlreadyCompleted)
}

var errResumedRunEnded = errors.New("the resumed run ended")

type resumeFakeProvider struct {
	providers.FlowProvider

	chainErr error
	onChain  func() error
	onResult func() error
	chains   map[int64][]string
}

func (p *resumeFakeProvider) PutInputToAgentChain(ctx context.Context, chainID int64, input string) error {
	if p.onChain != nil {
		return p.onChain()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.chainErr != nil {
		return p.chainErr
	}
	p.chains[chainID] = append(p.chains[chainID], input)

	return nil
}

func (p *resumeFakeProvider) GetTaskResult(ctx context.Context, _ int64) (*tools.TaskResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return nil, p.onResult()
}

type resumeFakeMsgLog struct {
	FlowMsgLogWorker

	inputs []string
}

func (m *resumeFakeMsgLog) PutTaskMsg(ctx context.Context, msgType database.MsglogType, _ int64, _, msg string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if msgType == database.MsglogTypeInput {
		m.inputs = append(m.inputs, msg)
	}

	return 1, nil
}

type resumeFakeSubtask struct {
	SubtaskWorker

	chainID     int64
	isDone      bool
	isAsking    bool
	provider    *resumeFakeProvider
	inputs      []string
	chainsAtRun [][]string
}

func (s *resumeFakeSubtask) GetSubtaskID() int64                       { return s.chainID - 10 }
func (s *resumeFakeSubtask) GetMsgChainID() int64                      { return s.chainID }
func (s *resumeFakeSubtask) GetTitle() string                          { return "" }
func (s *resumeFakeSubtask) GetDescription() string                    { return "" }
func (s *resumeFakeSubtask) GetResult(context.Context) (string, error) { return "", nil }
func (s *resumeFakeSubtask) IsCompleted() bool                         { return s.isDone }
func (s *resumeFakeSubtask) IsWaiting() bool                           { return s.isAsking }

func (s *resumeFakeSubtask) PutInput(ctx context.Context, input string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.inputs = append(s.inputs, input)

	return nil
}

func (s *resumeFakeSubtask) Run(context.Context) error {
	s.chainsAtRun = append(s.chainsAtRun, slices.Clone(s.provider.chains[s.chainID]))

	return errResumedRunEnded
}

type resumeFakePlan struct {
	SubtaskController

	subtasks []SubtaskWorker
	next     SubtaskWorker
	onPop    func() error
	onRefine func() error
}

func (p *resumeFakePlan) ListSubtasks(context.Context) []SubtaskWorker { return p.subtasks }

func (p *resumeFakePlan) PopSubtask(ctx context.Context, _ TaskUpdater) (SubtaskWorker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.onPop != nil {
		return nil, p.onPop()
	}

	return p.next, nil
}

func (p *resumeFakePlan) RefineSubtasks(context.Context) error { return p.onRefine() }

func newResumableTask(plan *resumeFakePlan, provider *resumeFakeProvider) (*taskWorker, *generatorFakeQuerier, *resumeFakeMsgLog) {
	q := &generatorFakeQuerier{}
	msgLog := &resumeFakeMsgLog{}

	return &taskWorker{
		mx:      &sync.RWMutex{},
		stc:     plan,
		updater: &noopFlowWorker{flowID: 7},
		waiting: true,
		taskCtx: &TaskContext{TaskID: 11, FlowContext: FlowContext{
			DB: q, FlowID: 7, Publisher: &cascadeFakePublisher{}, MsgLog: msgLog, Provider: provider,
		}},
	}, q, msgLog
}

func TestTask_PutInput_GoesToTheAgentTheResumedRunStarts(t *testing.T) {
	ctx := context.Background()
	newStopped := func() (*taskWorker, *resumeFakeSubtask, *resumeFakeProvider, *resumeFakeMsgLog) {
		provider := &resumeFakeProvider{chains: map[int64][]string{}}
		next := &resumeFakeSubtask{chainID: 32, provider: provider}
		plan := &resumeFakePlan{subtasks: []SubtaskWorker{&resumeFakeSubtask{chainID: 31, isDone: true}, next}, next: next}
		tw, _, msgLog := newResumableTask(plan, provider)

		return tw, next, provider, msgLog
	}

	t.Run("the message is logged at once and reaches the next agent once, before it runs", func(t *testing.T) {
		tw, next, provider, msgLog := newStopped()

		require.NoError(t, tw.PutInput(ctx, "skip port 22"))
		assert.Equal(t, []string{"skip port 22"}, msgLog.inputs)
		assert.Empty(t, provider.chains, "no agent is there to read it before the run resumes")

		require.ErrorIs(t, tw.Run(ctx), errResumedRunEnded)
		require.ErrorIs(t, tw.Run(ctx), errResumedRunEnded)

		assert.Equal(t, [][]string{{"skip port 22"}, {"skip port 22"}}, next.chainsAtRun)
	})

	t.Run("two messages reach the agent as one", func(t *testing.T) {
		tw, next, _, msgLog := newStopped()

		require.NoError(t, tw.PutInput(ctx, "skip port 22"))
		require.NoError(t, tw.PutInput(ctx, "and port 25"))
		require.ErrorIs(t, tw.Run(ctx), errResumedRunEnded)

		assert.Equal(t, []string{"skip port 22", "and port 25"}, msgLog.inputs)
		assert.Equal(t, [][]string{{"skip port 22\n\nand port 25"}}, next.chainsAtRun)
	})

	t.Run("a chain that does not take the message keeps it for the next resume", func(t *testing.T) {
		tw, next, provider, _ := newStopped()
		provider.chainErr = errors.New("the database answered 503")

		require.NoError(t, tw.PutInput(ctx, "skip port 22"))
		require.ErrorContains(t, tw.Run(ctx), "the database answered 503")
		assert.Empty(t, next.chainsAtRun, "the agent started without the message it was sent")
		assert.True(t, tw.IsWaiting())

		provider.chainErr = nil
		require.ErrorIs(t, tw.Run(ctx), errResumedRunEnded)
		assert.Equal(t, [][]string{{"skip port 22"}}, next.chainsAtRun)
	})

	t.Run("a subtask waiting on a question takes the answer itself", func(t *testing.T) {
		provider := &resumeFakeProvider{chains: map[int64][]string{}}
		asking := &resumeFakeSubtask{chainID: 32, isAsking: true, provider: provider}
		later := &resumeFakeSubtask{chainID: 33, isAsking: true, provider: provider}
		plan := &resumeFakePlan{subtasks: []SubtaskWorker{asking, later}, next: asking}
		tw, _, msgLog := newResumableTask(plan, provider)

		require.NoError(t, tw.PutInput(ctx, "yes, go on"))
		require.ErrorIs(t, tw.Run(ctx), errResumedRunEnded)

		assert.Equal(t, []string{"yes, go on"}, asking.inputs)
		assert.Empty(t, later.inputs)
		assert.Empty(t, msgLog.inputs, "the subtask logs its answer: the task would log it twice")
		assert.Equal(t, [][]string{nil}, asking.chainsAtRun)
	})

	t.Run("a task with no subtask left logs the message and goes on to its report", func(t *testing.T) {
		provider := &resumeFakeProvider{
			chains:   map[int64][]string{},
			onResult: func() error { return errors.New("reporter: 503") },
		}
		tw, _, msgLog := newResumableTask(&resumeFakePlan{}, provider)

		require.NoError(t, tw.PutInput(ctx, "skip port 22"))
		require.ErrorContains(t, tw.Run(ctx), "reporter: 503")

		assert.Equal(t, []string{"skip port 22"}, msgLog.inputs)
		assert.Empty(t, provider.chains)
	})

	t.Run("a task that is not waiting refuses the message", func(t *testing.T) {
		tw, _, _, msgLog := newStopped()
		tw.waiting = false

		require.ErrorContains(t, tw.PutInput(ctx, "skip port 22"), "task is not waiting")
		assert.Empty(t, msgLog.inputs)
	})
}

func TestTask_Run_LeavesATaskThatEndedShortWaitingForTheOperator(t *testing.T) {
	failure := errors.New("the model answered 503")
	cancelled := &pq.Error{Code: "57014", Message: "canceling statement due to user request"}

	for _, tc := range []struct {
		name      string
		step      string
		err       error
		isStopped bool
	}{
		{name: "a stop as the next subtask is planned", step: "plan"},
		{name: "a planner that fails on the next subtask", step: "plan", err: failure},
		{name: "a stop as the message reaches the next agent", step: "note"},
		{name: "a chain that does not take the message", step: "note", err: failure},
		{name: "a stop as the plan is refined", step: "refine"},
		{name: "a refiner that fails", step: "refine", err: failure},
		{name: "a stop the database answers by its own error as the plan is refined", step: "refine", err: cancelled, isStopped: true},
		{name: "a stop as the report is written", step: "report"},
		{name: "a reporter that fails", step: "report", err: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()

			endsTheStep := func() error {
				if tc.err == nil || tc.isStopped {
					stop()
				}
				if tc.err != nil {
					return tc.err
				}

				return ctx.Err()
			}
			provider := &resumeFakeProvider{chains: map[int64][]string{}, onResult: func() error { return nil }}
			plan := &resumeFakePlan{}
			switch tc.step {
			case "plan":
				plan.onPop = endsTheStep
			case "note":
				plan.next = &closingSubtask{}
				provider.onChain = endsTheStep
			case "refine":
				plan.next = &closingSubtask{}
				plan.onRefine = endsTheStep
			case "report":
				provider.onResult = endsTheStep
			}
			tw, q, _ := newResumableTask(plan, provider)
			tw.waiting = false
			if tc.step == "note" {
				tw.notes = []string{"skip port 22"}
			}

			require.Error(t, tw.Run(ctx))

			require.NotEmpty(t, q.taskStatus, "an open task that nothing runs reads running")
			assert.Equal(t, database.TaskStatusWaiting, q.taskStatus[len(q.taskStatus)-1].Status)
			assert.True(t, tw.IsWaiting())
		})
	}
}

func TestTask_Run_PicksUpASubtaskARunThatFailedLeftBehind(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		setup func(*runRowsDB, *agentFakeProvider)
	}{
		{"its chain could not be read", func(_ *runRowsDB, p *agentFakeProvider) {
			p.ensureErrs = []error{errors.New("the chain cannot be read")}
		}},
		{"the agent failed", func(_ *runRowsDB, p *agentFakeProvider) {
			p.performErr = errors.New("the model answered 503")
		}},
		{"the agent failed and the first waiting write failed with it", func(db *runRowsDB, p *agentFakeProvider) {
			p.performErr = errors.New("connection reset")
			db.refuses("UpdateSubtaskStatus:waiting")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB(31, 32)
			provider := &agentFakeProvider{}
			tc.setup(db, provider)
			tw := newTaskOfRealSubtasks(db, provider, &noopFlowWorker{flowID: 7})

			require.Error(t, tw.Run(ctx))
			assert.Equal(t, database.SubtaskStatusWaiting, db.status(31), "a subtask left running is never planned again")
			assert.True(t, tw.IsWaiting())

			require.NoError(t, tw.PutInput(ctx, "skip port 22"))
			require.NoError(t, tw.Run(ctx))

			assert.Equal(t, []int64{31, 32}, provider.performed, "a step of the plan was skipped")
			assert.Equal(t, database.TaskStatusFinished, db.snapshot().task)
		})
	}
}

func TestTask_Report_ClosesTheSubtasksOfAClosedTaskPastAStop(t *testing.T) {
	db := newRunRowsDB(31)
	fw := newBareFlowWorker(db, nil)
	t.Cleanup(fw.cancel)
	tw := newTaskOfRealSubtasks(db, &agentFakeProvider{}, fw)
	tw.waiting = true
	_, err := tw.stc.PopSubtask(t.Context(), tw)
	require.NoError(t, err)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	db.holds(func(_ context.Context, name string) {
		if name == "CreateResultMsgLog" {
			stop()
		}
	})

	require.NoError(t, tw.Report(ctx))

	assert.Equal(t, database.SubtaskStatusFinished, db.status(31), "a subtask left open under a finished task")
}

func TestTask_Run_WritesTheEndOfATaskPastAStop(t *testing.T) {
	for _, tc := range []struct{ name, statement string }{
		{"a stop as the flow is set waiting", "UpdateFlowStatus:waiting"},
		{"a stop as the containers of the flow are read", "GetFlowContainers"},
		{"a stop as the report goes on the log", "CreateResultMsgLog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB()
			db.rows.flow, db.rows.task = database.FlowStatusRunning, database.TaskStatusRunning
			fw := newBareFlowWorker(db, nil)
			t.Cleanup(fw.cancel)
			tw := newTaskOfRealSubtasks(db, &agentFakeProvider{}, fw)

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			db.holds(func(_ context.Context, name string) {
				if name == tc.statement {
					stop()
				}
			})

			require.NoError(t, tw.Run(ctx))

			assert.True(t, tw.IsCompleted())
			assert.Equal(t, runRows{database.FlowStatusWaiting, database.TaskStatusFinished, map[int64]database.SubtaskStatus{}},
				db.snapshot(), "a finished task under a flow reading running has no run left to take the flow off it")
			assert.Equal(t, database.FlowStatusWaiting, fw.flowCtx.Publisher.(*cascadeFakePublisher).lastFlowUpdate(),
				"the composer follows what is published and stays locked until a reload")
			assert.Equal(t, []string{"report"}, db.recordedReports(), "the report was paid for")
		})
	}
}

type settledSubtask struct {
	resumeFakeSubtask

	writes []database.SubtaskStatus
}

func (s *settledSubtask) GetStatus(context.Context) (database.SubtaskStatus, error) {
	return database.SubtaskStatusRunning, nil
}

func (s *settledSubtask) SetStatus(_ context.Context, status database.SubtaskStatus) error {
	s.writes = append(s.writes, status)

	return nil
}

func TestTask_Settle_LeavesWaitingWhatAFailedWriteLeftOpen(t *testing.T) {
	for _, tc := range []struct {
		name            string
		row             database.TaskStatus
		isUnreadable    bool
		wantRow         database.TaskStatus
		wantCompleted   bool
		wantWaiting     bool
		wantErr         error
		wantSubtaskRows []database.SubtaskStatus
	}{
		{
			name:            "a row left running",
			row:             database.TaskStatusRunning,
			wantRow:         database.TaskStatusWaiting,
			wantWaiting:     true,
			wantSubtaskRows: []database.SubtaskStatus{database.SubtaskStatusWaiting},
		},
		{
			name:            "a row left created before its first subtask ran",
			row:             database.TaskStatusCreated,
			wantRow:         database.TaskStatusWaiting,
			wantWaiting:     true,
			wantSubtaskRows: []database.SubtaskStatus{database.SubtaskStatusWaiting},
		},
		{
			name:          "a row written finished whose worker did not hear of it",
			row:           database.TaskStatusFinished,
			wantRow:       database.TaskStatusFinished,
			wantCompleted: true,
		},
		{
			name:          "a row written failed whose worker did not hear of it",
			row:           database.TaskStatusFailed,
			wantRow:       database.TaskStatusFailed,
			wantCompleted: true,
		},
		{
			name:         "a row that cannot be read",
			row:          database.TaskStatusRunning,
			isUnreadable: true,
			wantRow:      database.TaskStatusRunning,
			wantErr:      errRowsRefused,

			wantSubtaskRows: []database.SubtaskStatus{database.SubtaskStatusWaiting},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB(31)
			db.rows.task = tc.row
			fw := newBareFlowWorker(db, nil)
			t.Cleanup(fw.cancel)
			tw := newTaskOfRealSubtasks(db, &agentFakeProvider{}, fw)
			subtask := &settledSubtask{}
			tw.stc = &resumeFakePlan{subtasks: []SubtaskWorker{subtask}}
			if tc.isUnreadable {
				db.refuses("GetTask")
			}

			require.ErrorIs(t, tw.Settle(t.Context()), tc.wantErr)

			assert.Equal(t, tc.wantRow, db.snapshot().task)
			assert.Equal(t, tc.wantCompleted, tw.IsCompleted())
			assert.Equal(t, tc.wantWaiting, tw.IsWaiting())
			assert.Equal(t, tc.wantSubtaskRows, subtask.writes, "writing a subtask carries its status up to the task")
		})
	}
}

type deletedTaskRows struct {
	*runRowsDB
}

func (deletedTaskRows) GetTask(context.Context, int64) (database.Task, error) {
	return database.Task{}, sql.ErrNoRows
}

func (deletedTaskRows) UpdateTaskStatus(context.Context, database.UpdateTaskStatusParams) (database.Task, error) {
	return database.Task{}, sql.ErrNoRows
}

func TestTask_Settle_ClosesAWorkerWhoseRowIsGone(t *testing.T) {
	db := newRunRowsDB(31)
	fw := newBareFlowWorker(db, nil)
	t.Cleanup(fw.cancel)
	tw := newTaskOfRealSubtasks(db, &agentFakeProvider{}, fw)
	tw.taskCtx.DB = deletedTaskRows{db}

	require.NoError(t, tw.Settle(t.Context()))

	assert.True(t, tw.IsCompleted())
}

func TestTask_Report_LeavesATaskWhoseWriteUpCouldNotStartWaiting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		statement string
		isRefused bool
		wantErr   error
	}{
		{name: "a stop as its subtasks are read", statement: "GetTaskSubtasks", wantErr: context.Canceled},
		{name: "a stop as the flow is set running", statement: "UpdateFlowStatus:running", wantErr: context.Canceled},
		{name: "a stop as the containers of the flow are read", statement: "GetFlowContainers", wantErr: context.Canceled},
		{name: "a refused write as the flow is set running", statement: "UpdateFlowStatus:running", isRefused: true, wantErr: errRowsRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB(31)
			fw := newBareFlowWorker(db, nil)
			t.Cleanup(fw.cancel)
			tw := newTaskOfRealSubtasks(db, &agentFakeProvider{}, fw)
			tw.waiting = true

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if tc.isRefused {
				db.refuses(tc.statement)
			} else {
				db.holds(func(_ context.Context, name string) {
					if name == tc.statement {
						stop()
					}
				})
			}

			require.ErrorIs(t, tw.Report(ctx), tc.wantErr)

			assert.Equal(t, database.TaskStatusWaiting, db.snapshot().task, "a task reading running goes on by itself after a restart")
			assert.Equal(t, database.FlowStatusWaiting, db.snapshot().flow)
			assert.True(t, tw.IsWaiting(), "a task that does not read waiting turns the next message into a second task")
			assert.Equal(t, database.FlowStatusWaiting, fw.flowCtx.Publisher.(*cascadeFakePublisher).lastFlowUpdate())
		})
	}
}

type closingSubtask struct {
	SubtaskWorker
}

func (*closingSubtask) GetSubtaskID() int64                       { return 31 }
func (*closingSubtask) GetMsgChainID() int64                      { return 41 }
func (*closingSubtask) GetTitle() string                          { return "" }
func (*closingSubtask) GetDescription() string                    { return "" }
func (*closingSubtask) GetResult(context.Context) (string, error) { return "", nil }
func (*closingSubtask) Run(context.Context) error                 { return nil }
