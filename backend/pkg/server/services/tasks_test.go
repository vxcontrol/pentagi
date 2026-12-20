package services

import (
	"encoding/json"
	"net/http"
	"testing"

	"pentagi/pkg/server/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTasks_GetFlowTasks_ServesNothingOfADeletedFlow(t *testing.T) {
	db := seedLiveAndDeletedFlow(t)

	c, w := newFlowFileTestContext(http.MethodGet, "/flows/2/tasks/?page=1&pageSize=10&type=init", nil, []string{"tasks.view"}, 42, 2)
	NewTaskService(db).GetFlowTasks(c)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var tasks struct {
		Data struct {
			Tasks []models.Task `json:"tasks"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tasks))
	assert.Empty(t, tasks.Data.Tasks)
}
