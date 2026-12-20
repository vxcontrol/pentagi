package services

import (
	"encoding/json"
	"net/http"
	"testing"

	"pentagi/pkg/server/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func msglogIDs(t *testing.T, code int, body []byte) []uint64 {
	t.Helper()

	require.Equal(t, http.StatusOK, code, string(body))
	var resp struct {
		Data struct {
			MsgLogs []models.Msglog `json:"msglogs"`
			Total   uint64          `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	ids := []uint64{}
	for _, m := range resp.Data.MsgLogs {
		ids = append(ids, m.ID)
	}
	assert.Equal(t, uint64(len(ids)), resp.Data.Total, "the total counts what the page may show")

	return ids
}

func TestMsglogs_GetMsglogs_LeavesRowsOfADeletedFlowOut(t *testing.T) {
	db := seedLiveAndDeletedFlow(t)

	for _, privs := range [][]string{{"msglogs.view"}, {"msglogs.admin"}} {
		c, w := newFlowFileTestContext(http.MethodGet, "/msglogs/?page=1&pageSize=10&type=init", nil, privs, 42, 0)
		NewMsglogService(db).GetMsglogs(c)

		assert.Equal(t, []uint64{10}, msglogIDs(t, w.Code, w.Body.Bytes()), "%v", privs)
	}
}

func TestMsglogs_GetFlowMsglogs_ServesNothingOfADeletedFlow(t *testing.T) {
	db := seedLiveAndDeletedFlow(t)

	for _, privs := range [][]string{{"msglogs.view"}, {"msglogs.admin"}} {
		c, w := newFlowFileTestContext(http.MethodGet, "/flows/2/msglogs/?page=1&pageSize=10&type=init", nil, privs, 42, 2)
		NewMsglogService(db).GetFlowMsglogs(c)

		assert.Empty(t, msglogIDs(t, w.Code, w.Body.Bytes()), "%v", privs)
	}
}
