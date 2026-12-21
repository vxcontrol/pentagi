//go:build postgres

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"pentagi/pkg/server/rdb"

	"github.com/gin-gonic/gin"
	"github.com/jinzhu/gorm"
	_ "github.com/jinzhu/gorm/dialects/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type knowledgeRow struct {
	UUID string `gorm:"column:uuid"`
}

func (knowledgeRow) TableName() string { return "langchain_pg_embedding" }

func TestKnowledge_SQLMappers_ApplyTheirOperatorToAnID(t *testing.T) {
	dsn := os.Getenv("PENTAGI_TEST_DSN")
	if dsn == "" {
		t.Fatal("PENTAGI_TEST_DSN is unset; this tier needs a postgres to prove anything")
	}
	db, err := gorm.Open("postgres", dsn)
	require.NoError(t, err)
	db.DB().SetMaxOpenConns(1)
	db.LogMode(false)
	schema := fmt.Sprintf("knowledge_filters_%d", time.Now().UnixNano())
	require.NoError(t, db.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		db.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		db.Close()
	})
	require.NoError(t, db.Exec("SET search_path TO "+schema).Error)
	require.NoError(t, db.Exec(`CREATE TABLE langchain_pg_embedding (uuid text PRIMARY KEY, cmetadata json NOT NULL)`).Error)
	for i, meta := range []string{`{"user_id":5,"flow_id":1,"manual":true}`, `{"user_id":6,"flow_id":2}`, `{"user_id":7,"flow_id":2,"manual":false}`} {
		require.NoError(t, db.Exec(`INSERT INTO langchain_pg_embedding VALUES (?, ?)`, fmt.Sprintf("doc-%d", i+1), meta).Error)
	}

	list := func(t *testing.T, filters ...string) []string {
		t.Helper()
		gin.SetMode(gin.TestMode)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		raw := "type=filter&page=1&pageSize=10&sort[]=" + url.QueryEscape(`{"prop":"uuid_order","order":"ascending"}`)
		for _, f := range filters {
			raw += "&filters[]=" + url.QueryEscape(f)
		}
		c.Request = httptest.NewRequest(http.MethodGet, "/knowledge/?"+raw, nil)

		var q rdb.TableQuery
		require.NoError(t, c.ShouldBindQuery(&q))
		require.NoError(t, q.Init("langchain_pg_embedding", knowledgeSQLMappers))
		q.SetOrders([]func(*gorm.DB) *gorm.DB{func(db *gorm.DB) *gorm.DB { return db.Order("uuid ASC") }})

		var rows []knowledgeRow
		_, err := q.Query(db, &rows)
		require.NoError(t, err)
		out := []string{}
		for _, r := range rows {
			out = append(out, r.UUID)
		}
		return out
	}

	cases := []struct {
		name   string
		filter string
		want   []string
	}{
		{"equality", `{"field":"user_id","value":5,"operator":"="}`, []string{"doc-1"}},
		{"not equal leaves the other users", `{"field":"user_id","value":5,"operator":"!="}`, []string{"doc-2", "doc-3"}},
		{"greater than", `{"field":"user_id","value":5,"operator":">"}`, []string{"doc-2", "doc-3"}},
		{"at most", `{"field":"user_id","value":6,"operator":"<="}`, []string{"doc-1", "doc-2"}},
		{"at least", `{"field":"user_id","value":6,"operator":">="}`, []string{"doc-2", "doc-3"}},
		{"less than", `{"field":"user_id","value":6,"operator":"<"}`, []string{"doc-1"}},
		{"in a list", `{"field":"flow_id","value":[2],"operator":"in"}`, []string{"doc-2", "doc-3"}},
		{"a list with != leaves the rest", `{"field":"flow_id","value":[2],"operator":"!="}`, []string{"doc-1"}},
		{"manual", `{"field":"manual","value":true,"operator":"="}`, []string{"doc-1"}},
		{"not manual", `{"field":"manual","value":true,"operator":"!="}`, []string{"doc-2", "doc-3"}},
		{"not like manual", `{"field":"manual","value":true,"operator":"not like"}`, []string{"doc-2", "doc-3"}},
		{"an id written as text", `{"field":"flow_id","value":"2","operator":"="}`, []string{"doc-2", "doc-3"}},
		{"a list of ids written as text", `{"field":"flow_id","value":["1"],"operator":"in"}`, []string{"doc-1"}},
		{"manual written as text", `{"field":"manual","value":"true","operator":"="}`, []string{"doc-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, list(t, tc.filter))
		})
	}
}
