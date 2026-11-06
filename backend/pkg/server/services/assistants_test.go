package services

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssistants_CreateFlowAssistant_AnswersAnInvalidBodyWithBadRequest(t *testing.T) {
	c, w := newFlowFileTestContext(http.MethodPost, "/flows/42/assistants/", strings.NewReader(`{"provider":"openai"}`),
		[]string{"assistants.create"}, 7, 42)
	c.Request.Header.Set("Content-Type", "application/json")

	NewAssistantService(setupFlowFileServiceTestDB(t), nil, nil, nil).CreateFlowAssistant(c)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"Assistants.InvalidData"`)

	body := `{"input":"scan the host","provider":"openai","resource_ids":` + repeatedIDs(1, 10001) + `}`
	c, w = newFlowFileTestContext(http.MethodPost, "/flows/42/assistants/", strings.NewReader(body),
		[]string{"assistants.create", "resources.view"}, 7, 42)
	c.Request.Header.Set("Content-Type", "application/json")

	NewAssistantService(setupFlowFileServiceTestDB(t), nil, nil, nil).CreateFlowAssistant(c)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "'ResourceIDs' failed on the 'max' tag")
}

func TestAssistants_PatchAssistant_AnswersAnInvalidBodyWithBadRequest(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a body without an action", `{}`},
		{"an action the assistant does not have", `{"action":"finish"}`},
		{"a message naming ten thousand and one resources",
			`{"action":"input","input":"x","resource_ids":` + repeatedIDs(1, 10001) + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newFlowFileTestContext(http.MethodPut, "/flows/42/assistants/5", strings.NewReader(tc.body),
				[]string{"assistants.admin"}, 7, 42)
			c.Request.Header.Set("Content-Type", "application/json")

			NewAssistantService(setupFlowFileServiceTestDB(t), nil, nil, nil).PatchAssistant(c)

			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"code":"Assistants.InvalidData"`)
		})
	}
}

func TestAssistants_GetFlowAssistants_AnswersAStoredAssistantTheModelRefusesAsAServerFault(t *testing.T) {
	db := setupFlowFileServiceTestDB(t)
	seedFlow(t, db, 42, 7)
	require.NoError(t, db.Exec(`
		CREATE TABLE assistants (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			status TEXT NOT NULL DEFAULT 'created',
			title TEXT NOT NULL DEFAULT 'untitled',
			model TEXT NOT NULL DEFAULT '',
			model_provider_name TEXT NOT NULL DEFAULT '',
			model_provider_type TEXT NOT NULL DEFAULT 'openai',
			language TEXT NOT NULL DEFAULT 'english',
			flow_id INTEGER NOT NULL,
			msgchain_id INTEGER,
			trace_id TEXT,
			tool_call_id_template TEXT NOT NULL DEFAULT '',
			use_agents BOOLEAN NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			deleted_at DATETIME
		)
	`).Error)
	require.NoError(t, db.Exec(`INSERT INTO assistants (id, status, model, model_provider_name, flow_id,
		msgchain_id, trace_id, tool_call_id_template) VALUES (5, 'bogus', 'gpt', 'openai', 42, 1, 'trace', 'tcid')`).Error)

	c, w := newFlowFileTestContext(http.MethodGet, "/flows/42/assistants/?page=1&pageSize=5&type=init", nil,
		[]string{"assistants.view"}, 7, 42)

	NewAssistantService(db, nil, nil, nil).GetFlowAssistants(c)

	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"Internal"`, "the caller sent nothing it could correct")
}
