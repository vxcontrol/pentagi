package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"pentagi/pkg/database"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/providers/tester/mock"
	"pentagi/pkg/tools"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pausedFlowWorker struct {
	FlowWorker
}

func (pausedFlowWorker) GetStatus(context.Context) (database.FlowStatus, error) {
	return database.FlowStatusWaiting, nil
}

func (pausedFlowWorker) InvalidateTaskSubtasks(context.Context, int64, []int64) {}

type planQuerier struct {
	database.Querier

	mx       sync.Mutex
	tasks    []database.Task
	subtasks []database.Subtask
	lastID   int64
}

func (q *planQuerier) GetFlowTasks(ctx context.Context, _ int64) ([]database.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mx.Lock()
	defer q.mx.Unlock()

	return slices.Clone(q.tasks), nil
}

func (q *planQuerier) GetFlowSubtasks(ctx context.Context, _ int64) ([]database.Subtask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mx.Lock()
	defer q.mx.Unlock()

	return slices.Clone(q.subtasks), nil
}

func (q *planQuerier) GetTaskPlannedSubtasks(ctx context.Context, taskID int64) ([]database.Subtask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return q.planned(taskID), nil
}

func (q *planQuerier) DeleteSubtasks(ctx context.Context, ids []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mx.Lock()
	defer q.mx.Unlock()
	q.subtasks = slices.DeleteFunc(q.subtasks, func(st database.Subtask) bool { return slices.Contains(ids, st.ID) })

	return nil
}

func (q *planQuerier) CreateSubtask(ctx context.Context, arg database.CreateSubtaskParams) (database.Subtask, error) {
	if err := ctx.Err(); err != nil {
		return database.Subtask{}, err
	}
	q.mx.Lock()
	defer q.mx.Unlock()
	q.lastID++
	subtask := database.Subtask{
		ID: q.lastID, Status: arg.Status, Title: arg.Title, Description: arg.Description, TaskID: arg.TaskID,
	}
	q.subtasks = append(q.subtasks, subtask)

	return subtask, nil
}

func (q *planQuerier) planned(taskID int64) []database.Subtask {
	q.mx.Lock()
	defer q.mx.Unlock()

	return slices.DeleteFunc(slices.Clone(q.subtasks), func(st database.Subtask) bool {
		return st.TaskID != taskID || st.Status != database.SubtaskStatusCreated
	})
}

func TestAssistant_PatchAssistantFlowSubtasks_KeepsThePlanWithinTheSubtaskLimit(t *testing.T) {
	tests := []struct {
		name        string
		adds        int
		wantRefusal bool
		wantPlanned int
	}{
		{name: "a patch that fills the plan to the limit is applied", adds: 13, wantPlanned: 14},
		{name: "a patch one past the limit is refused and changes nothing", adds: 14, wantRefusal: true, wantPlanned: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			queries := &planQuerier{
				tasks: []database.Task{{ID: 7, Status: database.TaskStatusWaiting, Title: "assess", FlowID: 3}},
				subtasks: []database.Subtask{
					{ID: 1, Status: database.SubtaskStatusFinished, Title: "recon", TaskID: 7},
					{ID: 2, Status: database.SubtaskStatusCreated, Title: "scan", TaskID: 7},
				},
				lastID: 2,
			}
			ap := &assistantProvider{flowWorker: pausedFlowWorker{}, fp: flowProvider{
				mx: &sync.RWMutex{}, db: queries, flowID: 3,
				Provider: mock.NewProvider(provider.ProviderCustom, "custom", "model"),
			}}
			tool := tools.NewPatchFlowSubtasksTool(3, queries, ap.buildFlowManagerHandlers().PatchSubtasks)

			operations := make([]map[string]string, 0, tt.adds)
			for i := range tt.adds {
				operations = append(operations, map[string]string{
					"op": "add", "title": fmt.Sprintf("added %d", i+1), "description": "probe further",
				})
			}
			args, err := json.Marshal(map[string]any{"task_id": 7, "operations": operations, "message": "extend the plan"})
			require.NoError(t, err)

			_, err = tool.Handle(t.Context(), tools.PatchFlowSubtasksToolName, args)

			if tt.wantRefusal {
				require.True(t, errors.Is(err, tools.ErrFlowStateGuard), "a plan past the limit was answered with %v", err)
				assert.ErrorContains(t, err, "at most 15 subtasks")
			} else {
				require.NoError(t, err)
			}
			planned := queries.planned(7)
			assert.Len(t, planned, tt.wantPlanned)
			if tt.wantRefusal {
				assert.Equal(t, int64(2), planned[0].ID, "a refused patch rewrote the plan")
			}
		})
	}
}
