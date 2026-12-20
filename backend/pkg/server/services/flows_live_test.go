//go:build postgres

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jinzhu/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlows_GetFlows_GroupsLeaveDeletedRowsOut(t *testing.T) {
	dsn := os.Getenv("PENTAGI_TEST_DSN")
	if dsn == "" {
		t.Fatal("PENTAGI_TEST_DSN is unset; this tier needs a postgres to prove anything")
	}
	db, err := gorm.Open("postgres", dsn)
	require.NoError(t, err)
	db.DB().SetMaxOpenConns(1)
	db.LogMode(false)
	schema := fmt.Sprintf("grouped_%d", time.Now().UnixNano())
	require.NoError(t, db.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		db.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		db.Close()
	})
	for _, stmt := range []string{
		"SET search_path TO " + schema,
		`CREATE TABLE flows (id bigint PRIMARY KEY, user_id bigint NOT NULL, status text NOT NULL, deleted_at timestamptz)`,
		`CREATE TABLE assistants (id bigint PRIMARY KEY, flow_id bigint NOT NULL, status text NOT NULL, deleted_at timestamptz)`,
		`INSERT INTO flows VALUES (1, 42, 'running', NULL), (2, 42, 'finished', now())`,
		`INSERT INTO assistants VALUES (1, 1, 'running', NULL), (2, 1, 'failed', now())`,
	} {
		require.NoError(t, db.Exec(stmt).Error, stmt)
	}

	grouped := func(t *testing.T, body []byte) []string {
		t.Helper()
		var resp struct {
			Data struct {
				Grouped []string `json:"grouped"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &resp))
		return resp.Data.Grouped
	}

	for _, privs := range [][]string{{"flows.view"}, {"flows.admin"}} {
		c, w := newFlowFileTestContext(http.MethodGet, "/flows/?page=1&pageSize=10&type=init&group=status", nil, privs, 42, 0)
		NewFlowService(db, nil, nil, nil, nil).GetFlows(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, []string{"running"}, grouped(t, w.Body.Bytes()), "%v", privs)
	}

	c, w := newFlowFileTestContext(http.MethodGet, "/flows/1/assistants/?page=1&pageSize=10&type=init&group=status", nil, []string{"assistants.view"}, 42, 1)
	NewAssistantService(db, nil, nil, nil).GetFlowAssistants(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"running"}, grouped(t, w.Body.Bytes()))
}
