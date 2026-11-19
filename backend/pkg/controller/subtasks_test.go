package controller

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"pentagi/pkg/database"
	"pentagi/pkg/providers"
	"pentagi/pkg/tools"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func numberedPlan(n int) []tools.SubtaskInfo {
	plan := make([]tools.SubtaskInfo, n)
	for i := range plan {
		plan[i] = tools.SubtaskInfo{Title: fmt.Sprintf("step %d", i+1), Description: "do it"}
	}

	return plan
}

func subtaskTitles(subtasks []database.Subtask, status database.SubtaskStatus) []string {
	var titles []string
	for _, subtask := range subtasks {
		if subtask.Status == status {
			titles = append(titles, subtask.Title)
		}
	}

	return titles
}

func TestSubtasks_GenerateSubtasks_WritesNoMoreThanTheCeiling(t *testing.T) {
	q := &generatorFakeQuerier{}
	flowCtx := &FlowContext{
		DB: q, UserID: 3, FlowID: 7,
		Provider:  generatorFakeProvider{plan: numberedPlan(20)},
		Publisher: &cascadeFakePublisher{}, MsgLog: generatorFakeMsgLog{},
	}

	_, err := NewTaskWorker(context.Background(), flowCtx, "check the service", nil)

	require.NoError(t, err)
	titles := subtaskTitles(q.subtasks, database.SubtaskStatusCreated)
	require.Len(t, titles, 15)
	assert.Equal(t, "step 1", titles[0])
	assert.Equal(t, "step 15", titles[14], "the plan is cut from its tail")
}

func TestSubtasks_RefineSubtasks_LeavesTheRoomTheCeilingAllowsBesideWhatTheTaskHolds(t *testing.T) {
	var held []database.Subtask
	for i := range 12 {
		held = append(held, database.Subtask{ID: int64(i + 1), Status: database.SubtaskStatusFinished, Title: "done"})
	}
	held = append(held,
		database.Subtask{ID: 13, Status: database.SubtaskStatusCreated, Title: "old plan"},
		database.Subtask{ID: 14, Status: database.SubtaskStatusCreated, Title: "old plan"})
	q := &generatorFakeQuerier{subtasks: held}
	stc := NewSubtaskController(&TaskContext{
		TaskID:      5,
		FlowContext: FlowContext{DB: q, Provider: generatorFakeProvider{refined: numberedPlan(7)}},
	})

	require.NoError(t, stc.RefineSubtasks(context.Background()))

	assert.Equal(t, []string{"step 1", "step 2", "step 3"}, subtaskTitles(q.subtasks, database.SubtaskStatusCreated))
	assert.Len(t, subtaskTitles(q.subtasks, database.SubtaskStatusFinished), 12)
}

func TestSubtasks_GenerateSubtasks_RunsTheOriginalRequestForAnExplicitlyEmptyPlan(t *testing.T) {
	q := &generatorFakeQuerier{}
	pub := &cascadeFakePublisher{}
	flowCtx := &FlowContext{
		DB: q, UserID: 3, FlowID: 7,
		Provider:  generatorFakeProvider{plan: []tools.SubtaskInfo{}},
		Publisher: pub, MsgLog: generatorFakeMsgLog{},
	}
	const request = "Check the service and report what you find"

	worker, err := NewTaskWorker(context.Background(), flowCtx, request, nil)

	require.NoError(t, err)
	require.NotNil(t, worker)
	require.Len(t, q.subtasks, 1)
	assert.Equal(t, database.SubtaskStatusCreated, q.subtasks[0].Status)
	assert.Equal(t, "generated title", q.subtasks[0].Title)
	assert.Equal(t, request, q.subtasks[0].Description)
	assert.Empty(t, q.failedResults)
	require.Len(t, pub.taskSubtasks, 1)
	assert.Equal(t, q.subtasks, pub.taskSubtasks[0], "the executable fallback is published as the task plan")
}

func TestSubtasks_GenerateSubtasks_TakesAnAbsentPlanForAFailureRatherThanAnEmptyOne(t *testing.T) {
	q := &generatorFakeQuerier{}
	flowCtx := &FlowContext{
		DB: q, UserID: 3, FlowID: 7,
		Provider:  generatorFakeProvider{plan: nil},
		Publisher: &cascadeFakePublisher{}, MsgLog: generatorFakeMsgLog{},
	}

	_, err := NewTaskWorker(context.Background(), flowCtx, "check the service", nil)

	require.ErrorContains(t, err, "no subtasks generated")
	assert.Empty(t, q.subtasks, "a missing tool result must not turn into an executable request")
}

func TestSubtasks_RefineSubtasks_KeepsTheExistingPlanOnlyForModelFailures(t *testing.T) {
	modelFailure := fmt.Errorf("Moonshot refused the refinement: %w", providers.ErrAgentModelCall)
	storageFailure := errors.New("subtask read failed")
	for _, tc := range []struct {
		name        string
		plan        []database.Subtask
		providerErr error
		dbErr       error
		cancelled   bool
		wantErr     error
	}{
		{
			name: "model refusal keeps the next planned subtask",
			plan: []database.Subtask{{ID: 1, Status: database.SubtaskStatusFinished},
				{ID: 2, Status: database.SubtaskStatusCreated}},
			providerErr: modelFailure,
		},
		{
			name:        "model refusal without a remaining subtask still stops",
			plan:        []database.Subtask{{ID: 1, Status: database.SubtaskStatusFinished}},
			providerErr: modelFailure, wantErr: providers.ErrAgentModelCall,
		},
		{
			name:  "database failure still stops",
			dbErr: storageFailure, wantErr: storageFailure,
		},
		{
			name:        "cancelled model run still stops",
			plan:        []database.Subtask{{ID: 2, Status: database.SubtaskStatusCreated}},
			providerErr: modelFailure, cancelled: true, wantErr: providers.ErrAgentModelCall,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			q := &generatorFakeQuerier{subtasks: tc.plan, subtasksErr: tc.dbErr}
			stc := NewSubtaskController(&TaskContext{
				TaskID:      5,
				FlowContext: FlowContext{DB: q, Provider: generatorFakeProvider{refineErr: tc.providerErr}},
			})

			err := stc.RefineSubtasks(ctx)
			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.wantErr)
			}
			assert.Equal(t, tc.plan, q.subtasks, "refiner failure must not mutate the original plan")
		})
	}
}
