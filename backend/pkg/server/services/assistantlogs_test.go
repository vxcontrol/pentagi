package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"pentagi/pkg/server/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assistantlogIDs(t *testing.T, w *httptest.ResponseRecorder) []uint64 {
	t.Helper()

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp struct {
		Data struct {
			AssistantLogs []models.Assistantlog `json:"assistantlogs"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	ids := []uint64{}
	for _, l := range resp.Data.AssistantLogs {
		ids = append(ids, l.ID)
	}

	return ids
}

func TestAssistantlogs_GetAssistantlogs_LeavesADeletedAssistantOutOfBothLists(t *testing.T) {
	db := setupFlowFileServiceTestDB(t)
	for _, stmt := range []string{
		`CREATE TABLE assistants (id INTEGER PRIMARY KEY, flow_id INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'created', deleted_at DATETIME)`,
		`CREATE TABLE assistantlogs (id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT NOT NULL DEFAULT 'answer',
			message TEXT NOT NULL DEFAULT '', thinking TEXT, result TEXT NOT NULL DEFAULT '',
			result_format TEXT NOT NULL DEFAULT 'plain', flow_id INTEGER NOT NULL,
			assistant_id INTEGER NOT NULL, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO flows (id, user_id, status) VALUES (1, 42, 'running')`,
		`INSERT INTO assistants (id, flow_id) VALUES (5, 1)`,
		`INSERT INTO assistants (id, flow_id, deleted_at) VALUES (6, 1, CURRENT_TIMESTAMP)`,
		`INSERT INTO assistantlogs (id, flow_id, assistant_id, message) VALUES (50, 1, 5, 'live'), (60, 1, 6, 'deleted')`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}

	for _, privs := range [][]string{{"assistantlogs.view"}, {"assistantlogs.admin"}} {
		c, w := newFlowFileTestContext(http.MethodGet, "/flows/1/assistantlogs/?page=1&pageSize=10&type=init", nil, privs, 42, 1)
		NewAssistantlogService(db).GetFlowAssistantlogs(c)
		assert.Equal(t, []uint64{50}, assistantlogIDs(t, w), "%v per flow", privs)

		c, w = newFlowFileTestContext(http.MethodGet, "/assistantlogs/?page=1&pageSize=10&type=init", nil, privs, 42, 0)
		NewAssistantlogService(db).GetAssistantlogs(c)
		assert.Equal(t, []uint64{50}, assistantlogIDs(t, w), "%v of all flows", privs)
	}
}
