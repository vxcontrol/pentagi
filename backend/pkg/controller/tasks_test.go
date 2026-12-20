package controller

import (
	"context"
	"sync"
	"testing"
	"time"

	"pentagi/pkg/database"
	obs "pentagi/pkg/observability"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func startFlowPlanningATask(t *testing.T, db *runRowsDB, provider *agentFakeProvider) (*flowController, *flowWorker, chan error) {
	t.Helper()

	fw := newBareFlowWorker(db, nil)
	fw.flowCtx.Provider = provider
	fw.flowCtx.Executor = &callerFakeExecutor{}
	fw.tc = NewTaskController(fw.flowCtx)
	startFlowWorker(t, fw)

	fc := &flowController{
		db: db, mx: &sync.Mutex{}, flows: map[int64]*flowEntry{}, subs: &cascadeFakeSubscriptions{pub: &cascadeFakePublisher{}},
	}
	fc.register(reservedFlowID, fw)

	answered := make(chan error, 1)
	go func() { answered <- fw.PutInput(context.Background(), "scan the host", nil, nil) }()
	controllerReceive(t, provider.modelEntered, "the plan to be generated")

	return fc, fw, answered
}

func TestTasks_CreateTask_KeepsReportStopAndFinishAnsweringWhileThePlanIsGenerated(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	for _, tc := range []struct {
		name     string
		end      func(*flowController) error
		wantFlow database.FlowStatus
	}{
		{
			name:     "a Stop",
			end:      func(fc *flowController) error { return fc.StopFlow(context.Background(), reservedFlowID) },
			wantFlow: database.FlowStatusWaiting,
		},
		{
			name:     "a Finish",
			end:      func(fc *flowController) error { return fc.FinishFlow(context.Background(), reservedFlowID) },
			wantFlow: database.FlowStatusFinished,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newRunRowsDB()
			provider := &agentFakeProvider{modelGate: make(chan struct{}), modelEntered: make(chan struct{})}
			fc, fw, answered := startFlowPlanningATask(t, db, provider)

			reported := make(chan error, 1)
			go func() { reported <- fc.ReportFlow(context.Background(), reservedFlowID, 0) }()
			require.ErrorIs(t, controllerReceive(t, reported, "the report to be answered"), ErrNothingToReport)
			assert.Empty(t, fw.ListTasks(context.Background()), "a task with no plan yet is not there to report on")

			ended := make(chan error, 1)
			go func() { ended <- tc.end(fc) }()
			require.NoError(t, controllerReceive(t, ended, "the call to be answered"))

			assert.Equal(t, database.TaskStatusFinished, db.snapshot().task, "the generator went on, out of reach")
			assert.Equal(t, tc.wantFlow, db.snapshot().flow)
			_ = controllerReceive(t, answered, "the message to be answered")
		})
	}
}

func TestTasks_CreateTask_ListsTheTaskOnceItsPlanIsGenerated(t *testing.T) {
	obs.InitObserver(context.Background(), nil, nil, nil)

	db := newRunRowsDB()
	provider := &agentFakeProvider{modelGate: make(chan struct{}), modelEntered: make(chan struct{})}
	_, fw, answered := startFlowPlanningATask(t, db, provider)

	close(provider.modelGate)
	require.NoError(t, controllerReceive(t, answered, "the message to be answered"))

	require.Eventually(t, func() bool { return len(fw.ListTasks(context.Background())) == 1 },
		5*time.Second, time.Millisecond, "the created task never reached the list")
	assert.Equal(t, int64(11), fw.ListTasks(context.Background())[0].GetTaskID())
	require.Eventually(t, fw.ListTasks(context.Background())[0].IsCompleted, 5*time.Second, time.Millisecond)
}
