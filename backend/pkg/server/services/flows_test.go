package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"pentagi/pkg/controller"
	"pentagi/pkg/database"
	"pentagi/pkg/graph/subscriptions"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/server/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type flowsWorker struct {
	controller.FlowWorker
	touched *bool
}

func (w flowsWorker) Stop(context.Context) error { *w.touched = true; return nil }

func (w flowsWorker) Finish(context.Context) error { *w.touched = true; return nil }

func (w flowsWorker) Rename(context.Context, string) error { *w.touched = true; return nil }

func (w flowsWorker) PutInput(context.Context, string, provider.Provider, []database.UserResource) error {
	*w.touched = true
	return nil
}

// flowsCtrl answers every flow action with err and records which one it was asked for.
type flowsCtrl struct {
	controller.FlowController
	unloaded      bool
	err           error
	called        string
	flowID        int64
	workerTouched bool
	endRequest    func()
}

func (f *flowsCtrl) GetFlow(context.Context, int64) (controller.FlowWorker, error) {
	if f.unloaded {
		return nil, controller.ErrFlowNotFound
	}

	return flowsWorker{touched: &f.workerTouched}, nil
}

func (f *flowsCtrl) act(name string, flowID int64) error {
	f.called, f.flowID = name, flowID

	return f.err
}

func (f *flowsCtrl) StopFlow(_ context.Context, flowID int64) error {
	return f.act("StopFlow", flowID)
}

func (f *flowsCtrl) FinishFlow(_ context.Context, flowID int64) error {
	err := f.act("FinishFlow", flowID)
	if f.endRequest != nil {
		f.endRequest()
	}

	return err
}

func (f *flowsCtrl) RenameFlow(_ context.Context, flowID int64, _ string) error {
	return f.act("RenameFlow", flowID)
}

func (f *flowsCtrl) ReportFlow(_ context.Context, flowID int64, _ time.Duration) error {
	return f.act("ReportFlow", flowID)
}

func flowsName(name string) *string {
	return &name
}

func TestFlows_GetFlows_ServesThePageItCounts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rows      string
		target    string
		wantTrace *string
	}{
		{
			name:   "a flow whose trace id is still pending",
			rows:   `(1, 42, 'gpt', 'openai', 'openai', 'tcid', NULL, NULL)`,
			target: "/flows/?page=1&pageSize=5&type=init",
		},
		{
			name:      "a request without a page size",
			rows:      `(1, 42, 'gpt', 'openai', 'openai', 'tcid', 'trace-1', NULL)`,
			target:    "/flows/?page=1&type=init",
			wantTrace: flowsName("trace-1"),
		},
		{
			name: "a soft-deleted flow beside a live one",
			rows: `(1, 42, 'gpt', 'openai', 'openai', 'tcid', 'trace-1', NULL),
				(2, 42, 'gpt', 'openai', 'openai', 'tcid', 'trace-2', '2026-08-01 10:00:00')`,
			target:    "/flows/?page=1&pageSize=5&type=init",
			wantTrace: flowsName("trace-1"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupFlowFileServiceTestDB(t)
			require.NoError(t, db.Exec(`INSERT INTO flows (id, user_id, model, model_provider_name,
				model_provider_type, tool_call_id_template, trace_id, deleted_at) VALUES `+tc.rows).Error)

			c, w := newFlowFileTestContext(http.MethodGet, tc.target, nil, []string{"flows.view"}, 42, 0)

			NewFlowService(db, nil, nil, nil, nil).GetFlows(c)

			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var resp struct {
				Status string `json:"status"`
				Data   struct {
					Flows []models.Flow `json:"flows"`
					Total uint64        `json:"total"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.Equal(t, "success", resp.Status)
			require.Len(t, resp.Data.Flows, 1,
				"the answer counts %d rows and hands back %d: a page the caller cannot tell from an empty table",
				resp.Data.Total, len(resp.Data.Flows))
			assert.Equal(t, uint64(1), resp.Data.Total, "the total counts only the rows the page serves")
			assert.Equal(t, uint64(1), resp.Data.Flows[0].ID)
			assert.Equal(t, tc.wantTrace, resp.Data.Flows[0].TraceID)
		})
	}
}

func TestFlows_PatchFlow_RoutesStopFinishRenameAndReportThroughTheController(t *testing.T) {
	const (
		finish = `{"action":"finish"}`
		stop   = `{"action":"stop"}`
		rename = `{"action":"rename","name":"renamed"}`
		report = `{"action":"report"}`
	)

	for _, tc := range []struct {
		name     string
		body     string
		unloaded bool
		err      error
		wantCall string
		wantCode int
	}{
		{"finishing a flow", finish, false, nil, "FinishFlow", http.StatusOK},
		{"finishing a flow no worker is loaded for, as a retried finish is", finish, true, nil, "FinishFlow", http.StatusOK},
		{"finishing a flow the controller cannot find", finish, false, controller.ErrFlowNotFound, "FinishFlow", http.StatusNotFound},
		{"stopping a flow", stop, false, nil, "StopFlow", http.StatusOK},
		{"stopping a flow the controller cannot find", stop, false, controller.ErrFlowNotFound, "StopFlow", http.StatusNotFound},
		{"stopping a flow that finished while the caller waited", stop, false, controller.ErrFlowNotLoaded, "StopFlow", http.StatusNotFound},
		{"renaming a flow", rename, false, nil, "RenameFlow", http.StatusOK},
		{"renaming a flow no worker is loaded for, as a finished one is", rename, true, nil, "RenameFlow", http.StatusOK},
		{"stopping a flow no worker is loaded for", stop, true, controller.ErrFlowNotLoaded, "StopFlow", http.StatusNotFound},
		{"renaming a flow that is no longer loaded", rename, false, controller.ErrFlowNotLoaded, "RenameFlow", http.StatusNotFound},
		{"a report of a flow with nothing open is the caller's mistake", report, false,
			fmt.Errorf("report: %w", controller.ErrNothingToReport), "ReportFlow", http.StatusBadRequest},
		{"a report that could not start is a server fault", report, false,
			errors.New("flow 42 is stopped: context canceled"), "ReportFlow", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupFlowFileServiceTestDB(t)
			seedFlow(t, db, 42, 7)
			ctrl := &flowsCtrl{unloaded: tc.unloaded, err: tc.err}

			c, w := newFlowFileTestContext(http.MethodPut, "/flows/42", strings.NewReader(tc.body),
				[]string{"flows.admin"}, 7, 42)
			c.Request.Header.Set("Content-Type", "application/json")

			NewFlowService(db, nil, nil, ctrl, nil).PatchFlow(c)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			assert.Equal(t, tc.wantCall, ctrl.called, "REST and GraphQL must both serialise the action against the flow's other work")
			assert.Equal(t, int64(42), ctrl.flowID)
			assert.False(t, ctrl.workerTouched, "a worker driven behind the controller's back races its own finish or is already gone")
		})
	}
}

func TestFlows_PatchFlow_AnswersAnInvalidBodyWithBadRequest(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a body without an action", `{}`},
		{"an action the flow does not have", `{"action":"bogus"}`},
		{"a rename without a name", `{"action":"rename"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupFlowFileServiceTestDB(t)
			seedFlow(t, db, 42, 7)
			ctrl := &flowsCtrl{}

			c, w := newFlowFileTestContext(http.MethodPut, "/flows/42", strings.NewReader(tc.body),
				[]string{"flows.admin"}, 7, 42)
			c.Request.Header.Set("Content-Type", "application/json")

			NewFlowService(db, nil, nil, ctrl, nil).PatchFlow(c)

			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"code":"Flows.InvalidData"`)
			assert.Empty(t, ctrl.called)
			assert.False(t, ctrl.workerTouched)
		})
	}
}

func TestFlows_PatchFlow_TakesAtMostTenThousandResourceIDs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		ids        int
		wantCode   int
		wantWorker bool
	}{
		{"ten thousand", 10000, http.StatusOK, true},
		{"ten thousand and one", 10001, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupFlowFileServiceTestDB(t)
			seedFlow(t, db, 42, 7)
			seedResource(t, db, models.UserResource{UserID: 7, Hash: "h", Name: "a.txt", Path: "a.txt"})
			ctrl := &flowsCtrl{}

			body := `{"action":"input","input":"also check port 22","resource_ids":` + repeatedIDs(1, tc.ids) + `}`
			c, w := newFlowFileTestContext(http.MethodPut, "/flows/42", strings.NewReader(body),
				[]string{"flows.admin", "resources.view"}, 7, 42)
			c.Request.Header.Set("Content-Type", "application/json")

			NewFlowService(db, nil, nil, ctrl, nil).PatchFlow(c)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			assert.Equal(t, tc.wantWorker, ctrl.workerTouched)
		})
	}
}

func TestFlows_CreateFlow_AnswersAnInvalidBodyWithBadRequest(t *testing.T) {
	c, w := newFlowFileTestContext(http.MethodPost, "/flows/", strings.NewReader(`{"provider":"openai"}`),
		[]string{"flows.create"}, 7, 0)
	c.Request.Header.Set("Content-Type", "application/json")

	NewFlowService(setupFlowFileServiceTestDB(t), nil, nil, &flowsCtrl{}, nil).CreateFlow(c)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"Flows.InvalidData"`)

	body := `{"input":"scan the host","provider":"openai","resource_ids":` + repeatedIDs(1, 10001) + `}`
	c, w = newFlowFileTestContext(http.MethodPost, "/flows/", strings.NewReader(body),
		[]string{"flows.create", "resources.view"}, 7, 0)
	c.Request.Header.Set("Content-Type", "application/json")

	NewFlowService(setupFlowFileServiceTestDB(t), nil, nil, &flowsCtrl{}, nil).CreateFlow(c)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "'ResourceIDs' failed on the 'max' tag")
}

func TestFlows_GetFlows_AnswersAStoredFlowTheModelRefusesAsAServerFault(t *testing.T) {
	db := setupFlowFileServiceTestDB(t)
	require.NoError(t, db.Exec(`INSERT INTO flows (id, user_id, status, model, model_provider_name,
		model_provider_type, tool_call_id_template) VALUES (1, 42, 'bogus', 'gpt', 'openai', 'openai', 'tcid')`).Error)

	c, w := newFlowFileTestContext(http.MethodGet, "/flows/?page=1&pageSize=5&type=init", nil, []string{"flows.view"}, 42, 0)

	NewFlowService(db, nil, nil, nil, nil).GetFlows(c)

	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"Internal"`, "the caller sent nothing it could correct")
}

func TestFlows_GetFlowGraph_AnswersAStoredFlowTheModelRefusesAsAServerFault(t *testing.T) {
	db := setupFlowFileServiceTestDB(t)
	require.NoError(t, db.Exec(`CREATE TABLE tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, flow_id INTEGER NOT NULL)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE subtasks (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id INTEGER NOT NULL)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO flows (id, user_id, status, model, model_provider_name,
		model_provider_type, tool_call_id_template) VALUES (42, 7, 'bogus', 'gpt', 'openai', 'openai', 'tcid')`).Error)

	c, w := newFlowFileTestContext(http.MethodGet, "/flows/42/graph", nil,
		[]string{"flows.view", "tasks.view", "subtasks.view"}, 7, 42)

	NewFlowService(db, nil, nil, nil, nil).GetFlowGraph(c)

	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"Internal"`, "the caller sent nothing it could correct")
}

type favoritesQuerier struct {
	database.Querier
	dropped *database.DeleteFavoriteFlowParams
}

func (q favoritesQuerier) DeleteFavoriteFlow(
	ctx context.Context, arg database.DeleteFavoriteFlowParams,
) (database.UserPreference, error) {
	if err := ctx.Err(); err != nil {
		return database.UserPreference{}, err
	}
	*q.dropped = arg

	return database.UserPreference{UserID: arg.UserID}, nil
}

type favoritesSubs struct {
	subscriptions.SubscriptionsController
	announcedTo *int64
	announced   *bool
	frames      *[]string
}

type favoritesFlowPublisher struct {
	subscriptions.FlowPublisher
	frames *[]string
}

func (p favoritesFlowPublisher) FlowUpdated(ctx context.Context, flow database.Flow, _ []database.Container) {
	if ctx.Err() == nil {
		*p.frames = append(*p.frames, "updated "+string(flow.Status))
	}
}

func (p favoritesFlowPublisher) FlowDeleted(ctx context.Context, flow database.Flow, _ []database.Container) {
	if ctx.Err() == nil {
		*p.frames = append(*p.frames, "deleted "+string(flow.Status))
	}
}

func (s favoritesSubs) NewFlowPublisher(int64, int64) subscriptions.FlowPublisher {
	return favoritesFlowPublisher{frames: s.frames}
}

type favoritesSettingsPublisher struct {
	subscriptions.SettingsPublisher
	announced *bool
}

func (p favoritesSettingsPublisher) SettingsUserUpdated(ctx context.Context, _ database.UserPreference) {
	*p.announced = ctx.Err() == nil
}

func (s favoritesSubs) NewSettingsPublisher(userID int64) subscriptions.SettingsPublisher {
	*s.announcedTo = userID

	return favoritesSettingsPublisher{announced: s.announced}
}

func TestFlows_DeleteFlow_DropsTheFlowFromTheOwnersFavorites(t *testing.T) {
	for _, tc := range []struct {
		name           string
		finishOutlasts bool
	}{
		{"a finish within the request", false},
		{"a finish that outlasts the request", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupFlowFileServiceTestDB(t)
			require.NoError(t, db.Exec(`
				CREATE TABLE containers (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					type TEXT NOT NULL DEFAULT 'primary',
					name TEXT NOT NULL DEFAULT '',
					image TEXT NOT NULL DEFAULT '',
					status TEXT NOT NULL DEFAULT 'created',
					local_id TEXT,
					local_dir TEXT,
					flow_id INTEGER NOT NULL,
					created_at DATETIME,
					updated_at DATETIME
				)
			`).Error)
			seedFlow(t, db, 42, 7)

			dropped := database.DeleteFavoriteFlowParams{}
			announced := false
			announcedTo := int64(0)
			frames := []string{}

			flows := &flowsCtrl{}
			c, w := newFlowFileTestContext(http.MethodDelete, "/flows/42", nil, []string{"flows.admin"}, 9, 42)
			if tc.finishOutlasts {
				ctx, cancel := context.WithCancel(c.Request.Context())
				defer cancel()
				c.Request = c.Request.WithContext(ctx)
				flows.endRequest = cancel
			}

			NewFlowService(
				db,
				favoritesQuerier{dropped: &dropped},
				nil,
				flows,
				favoritesSubs{announced: &announced, announcedTo: &announcedTo, frames: &frames},
			).DeleteFlow(c)

			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, database.DeleteFavoriteFlowParams{FlowID: 42, UserID: 7}, dropped,
				"the id of a deleted flow stays starred")
			require.True(t, announced,
				"favorites changed without SettingsUserUpdated, so a connected client keeps the dead id")
			require.Equal(t, int64(7), announcedTo,
				"SettingsUserUpdated announced to the caller instead of the owner")
			assert.Len(t, frames, 2, "a frame of the deleted flow was lost")
		})
	}
}

func TestFlows_DeleteFlow_AnswersAndPublishesTheRowItDeleted(t *testing.T) {
	db := setupFlowFileServiceTestDB(t)
	require.NoError(t, db.Exec(`CREATE TABLE containers (id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT NOT NULL DEFAULT 'primary',
		name TEXT NOT NULL DEFAULT '', image TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'created', local_id TEXT,
		local_dir TEXT, flow_id INTEGER NOT NULL, created_at DATETIME, updated_at DATETIME)`).Error)
	seedFlow(t, db, 42, 7)
	require.NoError(t, db.Exec(`UPDATE flows SET status = 'running' WHERE id = 42`).Error)

	dropped := database.DeleteFavoriteFlowParams{}
	announced := false
	announcedTo := int64(0)
	frames := []string{}
	flows := &flowsCtrl{endRequest: func() {
		require.NoError(t, db.Exec(`UPDATE flows SET status = 'finished' WHERE id = 42`).Error)
	}}
	c, w := newFlowFileTestContext(http.MethodDelete, "/flows/42", nil, []string{"flows.admin"}, 7, 42)

	NewFlowService(
		db,
		favoritesQuerier{dropped: &dropped},
		nil,
		flows,
		favoritesSubs{announced: &announced, announcedTo: &announcedTo, frames: &frames},
	).DeleteFlow(c)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp struct {
		Data models.Flow `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.FlowStatus("finished"), resp.Data.Status, "the answer carries the status from before the finish")
	assert.NotNil(t, resp.Data.DeletedAt, "the answer says the flow is not deleted")
	assert.Equal(t, []string{"updated finished", "deleted finished"}, frames)
}

func TestFlows_ListJoins_LeaveDeletedFlowsOut(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)

	join := regexp.MustCompile(`JOIN flows f ON [^"` + "`" + `]*`)
	checked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "analytics.go" {
			continue
		}
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, clause := range join.FindAllString(string(src), -1) {
			checked++
			assert.Contains(t, clause, "f.deleted_at IS NULL", "%s: %s", file, clause)
		}
	}
	assert.Greater(t, checked, 50, "the scan found the joins it guards")
}
