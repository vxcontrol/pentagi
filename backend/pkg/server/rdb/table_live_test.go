//go:build postgres

package rdb

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jinzhu/gorm"
	_ "github.com/jinzhu/gorm/dialects/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type thing struct {
	ID              uint64   `gorm:"primary_key"`
	Title           string   `gorm:"column:title"`
	Status          string   `gorm:"column:status"`
	FlowID          uint64   `gorm:"column:flow_id"`
	CallID          string   `gorm:"column:call_id"`
	DurationSeconds *float64 `gorm:"column:duration_seconds"`
}

func (thing) TableName() string { return "things" }

var thingMappers = map[string]any{
	"id":               "{{table}}.id",
	"title":            "{{table}}.title",
	"status":           "{{table}}.status",
	"flow_id":          "{{table}}.flow_id",
	"call_id":          "{{table}}.call_id",
	"local_id":         "{{table}}.local_id",
	"duration_seconds": "{{table}}.duration_seconds",
	"args":             "{{table}}.args",
	"data":             "({{table}}.title || ' ' || {{table}}.status)",
}

func openThings(t *testing.T) *gorm.DB {
	t.Helper()

	dsn := os.Getenv("PENTAGI_TEST_DSN")
	if dsn == "" {
		t.Fatal("PENTAGI_TEST_DSN is unset; this tier needs a postgres to prove anything")
	}
	db, err := gorm.Open("postgres", dsn)
	require.NoError(t, err)
	db.DB().SetMaxOpenConns(1)
	db.LogMode(false)

	schema := fmt.Sprintf("rdb_%d", time.Now().UnixNano())
	require.NoError(t, db.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		db.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		db.Close()
	})
	require.NoError(t, db.Exec("SET search_path TO "+schema).Error)
	require.NoError(t, db.Exec(`CREATE TABLE things (id bigserial PRIMARY KEY, title text NOT NULL, status text NOT NULL,
		flow_id bigint NOT NULL, call_id text NOT NULL, duration_seconds double precision,
		local_id text NOT NULL DEFAULT '', args json NOT NULL DEFAULT '{}')`).Error)

	rows := []struct {
		title, status, callID string
		flowID                int
		seconds               any
	}{
		{"Alpha scan", "running", "call_1", 1, 9.5},
		{"beta probe", "finished", "call_2", 1, 10.0},
		{"gamma", "failed", "call_10", 2, nil},
		{"alphabet", "running", "x_1", 2, 100.25},
		{"Delta", "finished", "call_3", 3, 2.0},
		{"epsilon", "running", "call_4", 3, 0.5},
	}
	for i, r := range rows {
		localID := "cd"
		if i < 2 {
			localID = "xABx"
		}
		require.NoError(t, db.Exec(`INSERT INTO things (title, status, call_id, flow_id, duration_seconds, local_id) VALUES (?, ?, ?, ?, ?, ?)`,
			r.title, r.status, r.callID, r.flowID, r.seconds, localID).Error)
	}
	return db
}

func bindQuery(t *testing.T, raw string) (TableQuery, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/things/?"+raw, nil)

	var q TableQuery
	return q, c.ShouldBindQuery(&q)
}

func runQuery(t *testing.T, db *gorm.DB, raw string) ([]uint64, uint64, error) {
	t.Helper()
	q, err := bindQuery(t, raw)
	require.NoError(t, err, raw)
	require.NoError(t, q.Init("things", thingMappers))

	var out []thing
	total, err := q.Query(db, &out)
	ids := make([]uint64, len(out))
	for i, r := range out {
		ids[i] = r.ID
	}
	return ids, total, err
}

func filter(field string, value any, op string) string {
	body := fmt.Sprintf(`{"field":%q,"value":%s`, field, value)
	if op != "" {
		body += fmt.Sprintf(`,"operator":%q`, op)
	}
	return "filters[]=" + url.QueryEscape(body+"}")
}

func sortBy(prop, order string) string {
	return "sort[]=" + url.QueryEscape(fmt.Sprintf(`{"prop":%q,"order":%q}`, prop, order))
}

func TestTable_Query_ServesTheIncrementalReadsAClientMakes(t *testing.T) {
	db := openThings(t)

	ids, total, err := runQuery(t, db, "type=filter&page=1&pageSize=1000&"+filter("id", "3", ">")+"&"+sortBy("id", "ascending"))
	require.NoError(t, err)
	assert.Equal(t, []uint64{4, 5, 6}, ids, "rows past the client's last id, oldest first")
	assert.Equal(t, uint64(3), total)

	ids, _, err = runQuery(t, db, "type=filter&page=1&pageSize=1000&"+filter("id", "1", ">")+"&"+filter("flow_id", "2", "=")+"&"+sortBy("id", "ascending"))
	require.NoError(t, err)
	assert.Equal(t, []uint64{3, 4}, ids)

	var pages [][]uint64
	for page := 1; page <= 3; page++ {
		ids, _, err := runQuery(t, db, fmt.Sprintf("type=filter&page=%d&pageSize=4&%s", page, sortBy("id", "ascending")))
		require.NoError(t, err)
		pages = append(pages, ids)
	}
	assert.Equal(t, [][]uint64{{1, 2, 3, 4}, {5, 6}, {}}, pages, "snapshots page until an empty page")
}

func TestTable_Query_ServesWhatTheAPIAlreadyPromises(t *testing.T) {
	db := openThings(t)

	cases := []struct {
		name  string
		query string
		want  []uint64
		total uint64
	}{
		{"newest first by default", "type=init&page=1&pageSize=3", []uint64{6, 5, 4}, 6},
		{"second page", "type=page&page=2&pageSize=4", []uint64{2, 1}, 6},
		{"unlimited page", "type=init&page=1&pageSize=-1", []uint64{6, 5, 4, 3, 2, 1}, 6},
		{"like ignores case", "type=filter&page=1&pageSize=10&" + filter("title", `"ALPHA"`, "like"), []uint64{4, 1}, 2},
		{"not like on a scalar", "type=filter&page=1&pageSize=10&" + filter("title", `"alpha"`, "not like"), []uint64{6, 5, 3, 2}, 4},
		{"equality on an id", "type=filter&page=1&pageSize=10&" + filter("flow_id", "3", "="), []uint64{6, 5}, 2},
		{"in with a list", "type=filter&page=1&pageSize=10&" + filter("status", `["running","failed"]`, "in"), []uint64{6, 4, 3, 1}, 4},
		{"a list with like is an exact match", "type=filter&page=1&pageSize=10&" + filter("status", `["RUNNING"]`, "like"), []uint64{6, 4, 1}, 3},
		{"search over the data blob", "type=filter&page=1&pageSize=10&" + filter("data", `"finished"`, "like"), []uint64{5, 2}, 2},
		{"sort by a text field follows the database collation", "type=sort&page=1&pageSize=10&" + sortBy("title", "ascending"), []uint64{4, 1, 2, 5, 6, 3}, 6},
		{"legacy: an unknown sort field is ignored", "type=sort&page=1&pageSize=2&" + sortBy("secret", "ascending"), []uint64{6, 5}, 6},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids, total, err := runQuery(t, db, tc.query)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ids)
			assert.Equal(t, tc.total, total)
		})
	}
}

func TestTable_Query_AppliesAListAndAMissingOperatorAsWritten(t *testing.T) {
	db := openThings(t)

	cases := []struct {
		name  string
		query string
		want  []uint64
	}{
		{"a list with != excludes every listed value", "type=filter&page=1&pageSize=10&" + filter("status", `["running","failed"]`, "!="), []uint64{5, 2}},
		{"a list with not like excludes every pattern", "type=filter&page=1&pageSize=10&" + filter("title", `["alpha","GAMMA"]`, "not like"), []uint64{6, 5, 2}},
		{"no operator on text means like", "type=filter&page=1&pageSize=10&" + filter("title", `"ALPHA"`, ""), []uint64{4, 1}},
		{"no operator on an id means equality", "type=filter&page=1&pageSize=10&" + filter("flow_id", "3", ""), []uint64{6, 5}},
		{"no order means ascending", "type=sort&page=1&pageSize=10&sort[]=" + url.QueryEscape(`{"prop":"title"}`), []uint64{4, 1, 2, 5, 6, 3}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids, _, err := runQuery(t, db, tc.query)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ids)
		})
	}
}

func TestTable_Query_CallsAValueThatDoesNotFitItsColumnTheCallersError(t *testing.T) {
	db := openThings(t)

	for name, query := range map[string]string{
		"text for an id":       filter("flow_id", `"abc"`, "="),
		"text in an id list":   filter("flow_id", `["abc"]`, "in"),
		"a fraction for an id": filter("flow_id", "1.5", "="),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runQuery(t, db, "type=filter&page=1&pageSize=10&"+query)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrInvalidFilterValue)

			q, err := bindQuery(t, "type=filter&page=1&pageSize=10&group=status&"+query)
			require.NoError(t, err)
			require.NoError(t, q.Init("things", thingMappers))
			var grouped []string
			_, err = q.QueryGrouped(db, &grouped)
			assert.ErrorIs(t, err, ErrInvalidFilterValue, "the grouped form of the same list")
		})
	}
}

func TestTable_Query_ComparesAFieldByWhatItsColumnHolds(t *testing.T) {
	db := openThings(t)

	cases := []struct {
		name  string
		query string
		want  []uint64
	}{
		{"seconds compare as numbers", "type=filter&page=1&pageSize=10&" + filter("duration_seconds", "9", ">"), []uint64{4, 2, 1}},
		{"seconds sort as numbers", "type=sort&page=1&pageSize=10&" + sortBy("duration_seconds", "ascending"), []uint64{6, 5, 1, 2, 4, 3}},
		{"a call id is text to search in", "type=filter&page=1&pageSize=10&" + filter("call_id", `"CALL_1"`, "like"), []uint64{3, 1}},
		{"a call id matches exactly whatever its case", "type=filter&page=1&pageSize=10&" + filter("call_id", `"CALL_1"`, "="), []uint64{1}},
		{"a call id excluded whatever its case", "type=filter&page=1&pageSize=10&" + filter("call_id", `"CALL_1"`, "!="), []uint64{6, 5, 4, 3, 2}},
		{"text equality ignores case", "type=filter&page=1&pageSize=10&" + filter("status", `"Running"`, "="), []uint64{6, 4, 1}},
		{"text inequality ignores case", "type=filter&page=1&pageSize=10&" + filter("status", `"Running"`, "!="), []uint64{5, 3, 2}},
		{"a local id is text too", "type=filter&page=1&pageSize=10&" + filter("local_id", `"AB"`, "like"), []uint64{2, 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids, _, err := runQuery(t, db, tc.query)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ids)
		})
	}
}

func TestTable_QueryGrouped_ReturnsEachValueAsStored(t *testing.T) {
	db := openThings(t)
	require.NoError(t, db.Exec(`INSERT INTO things (title, status, call_id, flow_id, args) VALUES
		('zeta', 'running', 'toolu_01AbC', 4, '{"Path":"/etc"}'), ('eta', 'running', 'toolu_01abc', 4, '{"path":"/etc"}')`).Error)

	for _, tc := range []struct {
		group string
		want  []string
	}{
		{"call_id", []string{"toolu_01AbC", "toolu_01abc"}},
		{"args", []string{`{"Path":"/etc"}`, `{"path":"/etc"}`}},
	} {
		t.Run(tc.group, func(t *testing.T) {
			q, err := bindQuery(t, "type=filter&page=1&pageSize=-1&group="+tc.group+"&"+filter("flow_id", "4", "="))
			require.NoError(t, err)
			require.NoError(t, q.Init("things", thingMappers))

			var grouped []string
			total, err := q.QueryGrouped(db, &grouped)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, grouped)
			assert.Equal(t, uint64(2), total)
		})
	}
}
