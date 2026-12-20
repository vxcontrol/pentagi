package rdb

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jinzhu/gorm"
	_ "github.com/jinzhu/gorm/dialects/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTable_PageOffset_StaysPastTheRowsAlreadySkipped(t *testing.T) {
	tests := []struct {
		name string
		page int
		size int
		want int
	}{
		{name: "first page", page: 1, size: 5, want: 0},
		{name: "second page", page: 2, size: 5, want: 5},
		{name: "no page size to divide by", page: 7, size: 0, want: 0},
		{name: "widest product that fits", page: 1844674407370955162, size: 5, want: 9223372036854775805},
		{name: "product wider than the counter", page: 1844674407370955163, size: 5, want: math.MaxInt},
		{name: "widest page of all", page: math.MaxInt, size: 5, want: math.MaxInt},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pageOffset(tt.page, tt.size)

			if got < 0 {
				t.Fatalf("page %d of %d starts %d rows in, and a driver drops a negative offset instead of refusing it — the caller gets the first page", tt.page, tt.size, got)
			}

			if got != tt.want {
				t.Errorf("page %d of %d starts after %d rows, want %d", tt.page, tt.size, got, tt.want)
			}
		})
	}
}

func TestTable_Init_AppliesTheDeclaredPageSize(t *testing.T) {
	tests := []struct {
		name string
		size int
		want int
	}{
		{name: "absent", size: 0, want: 5},
		{name: "unlimited", size: -1, want: -1},
		{name: "asked for", size: 20, want: 20},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := TableQuery{Page: 1, Size: tt.size, Type: "init"}

			if err := query.Init("flows", nil); err != nil {
				t.Fatalf("Init: %v", err)
			}

			if query.Size != tt.want {
				t.Errorf("page size %d became %d, want %d", tt.size, query.Size, tt.want)
			}
		})
	}

	field, ok := reflect.TypeFor[TableQuery]().FieldByName("Size")
	if !ok {
		t.Fatal("TableQuery has no Size field — the tag this check reads has moved")
	}

	if declared := field.Tag.Get("default"); declared != "5" {
		t.Errorf("the tag promises callers a page of %s and Swagger repeats it, while a request without pageSize gets 5", declared)
	}
}

type tableOwnRow struct {
	ID uint64
}

func (tableOwnRow) TableName() string { return "table_own_rows" }

func TestTable_Query_ReadsTheTableItWasGivenNotTheModelsOwn(t *testing.T) {
	db, err := gorm.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	// every pooled connection to ":memory:" opens its own empty database
	db.DB().SetMaxOpenConns(1)

	for _, stmt := range []string{
		"CREATE TABLE table_own_rows (id INTEGER PRIMARY KEY)",
		"CREATE TABLE table_given_rows (id INTEGER PRIMARY KEY)",
		"INSERT INTO table_own_rows (id) VALUES (3), (4)",
		"INSERT INTO table_given_rows (id) VALUES (7)",
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	query := TableQuery{Page: 1, Size: 5, Type: "init"}
	if err := query.Init("table_given_rows", nil); err != nil {
		t.Fatalf("Init: %v", err)
	}

	var rows []tableOwnRow
	total, err := query.Query(db, &rows)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}

	if total != 1 || !reflect.DeepEqual(rows, []tableOwnRow{{ID: 7}}) {
		t.Errorf("Query counted %d and read %v, want the one row 7 of table_given_rows", total, rows)
	}
}

func TestTable_DataFilter_HandsAFilterFuncItsOperatorWithOrWithoutItsNamedType(t *testing.T) {
	var seen []string
	record := func(q *TableQuery, db *gorm.DB, op string, value any) *gorm.DB {
		seen = append(seen, op)
		return db
	}

	query := TableQuery{Page: 1, Type: "filter", Filters: []TableFilter{
		{Field: "named", Value: float64(1), Operator: "!="},
		{Field: "literal", Value: float64(1), Operator: ">"},
	}}
	if err := query.Init("things", map[string]any{"named": FilterFunc(record), "literal": record}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	query.DataFilter()(&gorm.DB{})

	sort.Strings(seen)
	if !reflect.DeepEqual(seen, []string{"!=", ">"}) {
		t.Errorf("filter funcs saw operators %v, want both != and >", seen)
	}
}

type statementLog struct{ statements []string }

func (l *statementLog) Print(v ...any) {
	if len(v) > 4 && v[0] == "sql" {
		l.statements = append(l.statements, fmt.Sprintf("%v %v", v[3], v[4]))
	}
}

var filteredThings = map[string]any{
	"id":               "{{table}}.id",
	"title":            "{{table}}.title",
	"status":           "{{table}}.status",
	"flow_id":          "{{table}}.flow_id",
	"call_id":          "{{table}}.call_id",
	"local_id":         "{{table}}.local_id",
	"duration_seconds": "{{table}}.duration_seconds",
}

func boundThings(t *testing.T, raw string) TableQuery {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/things/?page=1&pageSize=10&"+raw, nil)

	var q TableQuery
	require.NoError(t, c.ShouldBindQuery(&q), raw)
	require.NoError(t, q.Init("things", filteredThings))

	return q
}

func thingFilter(body string) string { return "type=filter&filters[]=" + url.QueryEscape(body) }

func TestTable_Query_CompilesAFilterAsWritten(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"text equality ignores case", thingFilter(`{"field":"status","value":"Running","operator":"="}`),
			"WHERE (LOWER(things.status::text) = ?) ORDER BY id DESC LIMIT 10 OFFSET 0 [running]"},
		{"text inequality ignores case", thingFilter(`{"field":"status","value":"Running","operator":"!="}`),
			"WHERE (LOWER(things.status::text) != ?) ORDER BY id DESC LIMIT 10 OFFSET 0 [running]"},
		{"a list with != excludes", thingFilter(`{"field":"flow_id","value":[3,4],"operator":"!="}`),
			"WHERE (things.flow_id not in (?,?)) ORDER BY id DESC LIMIT 10 OFFSET 0 [3 4]"},
		{"a list with not like excludes every pattern", thingFilter(`{"field":"title","value":["Alpha"],"operator":"not like"}`),
			"WHERE (LOWER(things.title::text) NOT LIKE ALL (ARRAY[?])) ORDER BY id DESC LIMIT 10 OFFSET 0 [%alpha%]"},
		{"a call id is text to search in", thingFilter(`{"field":"call_id","value":"CALL","operator":"like"}`),
			"WHERE (LOWER(things.call_id::text) like ?) ORDER BY id DESC LIMIT 10 OFFSET 0 [%call%]"},
		{"a local id is text to search in", thingFilter(`{"field":"local_id","value":"AB","operator":"like"}`),
			"WHERE (LOWER(things.local_id::text) like ?) ORDER BY id DESC LIMIT 10 OFFSET 0 [%ab%]"},
		{"seconds compare as numbers", thingFilter(`{"field":"duration_seconds","value":9,"operator":">"}`),
			"WHERE (things.duration_seconds > ?) ORDER BY id DESC LIMIT 10 OFFSET 0 [9]"},
		{"seconds sort as numbers", "type=sort&sort[]=" + url.QueryEscape(`{"prop":"duration_seconds","order":"ascending"}`),
			"ORDER BY things.duration_seconds ASC,id DESC LIMIT 10 OFFSET 0 []"},
		{"no order means ascending", "type=sort&sort[]=" + url.QueryEscape(`{"prop":"title"}`),
			"ORDER BY LOWER(things.title::text) ASC,id DESC LIMIT 10 OFFSET 0 []"},
		{"a call id groups as stored", "type=init&group=call_id",
			`SELECT CAST(things.call_id AS text) FROM "things"  WHERE (CAST(things.call_id AS text) IS NOT NULL) GROUP BY CAST(things.call_id AS text) []`},
		{"a flow id groups as a number", "type=init&group=flow_id",
			`SELECT things.flow_id FROM "things"  WHERE (things.flow_id IS NOT NULL) GROUP BY things.flow_id []`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := gorm.Open("sqlite3", ":memory:")
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			db.DB().SetMaxOpenConns(1)
			require.NoError(t, db.Exec("CREATE TABLE things (id INTEGER PRIMARY KEY, title TEXT, status TEXT, flow_id INTEGER, "+
				"call_id TEXT, local_id TEXT, duration_seconds REAL)").Error)
			log := &statementLog{}
			db.LogMode(true)
			db.SetLogger(log)

			q := boundThings(t, tc.raw)
			if q.Group != "" {
				var grouped []string
				_, _ = q.QueryGrouped(db, &grouped)
			} else {
				var rows []struct{ ID uint64 }
				_, _ = q.Query(db, &rows)
			}

			require.NotEmpty(t, log.statements)
			last := log.statements[len(log.statements)-1]
			assert.True(t, strings.HasSuffix(last, tc.want), "got %q", last)
		})
	}
}
