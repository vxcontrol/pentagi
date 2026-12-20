package services

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"pentagi/pkg/database"
	knowledgepkg "pentagi/pkg/database/knowledge"
	gqlmodel "pentagi/pkg/graph/model"
	"pentagi/pkg/graph/subscriptions"

	"github.com/gin-gonic/gin"
	"github.com/jinzhu/gorm"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type refusingKnowledgeStore struct {
	knowledgepkg.KnowledgeStore
	err error
}

func (s refusingKnowledgeStore) CreateDocument(
	_ context.Context, _ int64, _ gqlmodel.CreateKnowledgeDocumentInput,
) (*gqlmodel.KnowledgeDocument, error) {
	return nil, s.err
}

func (s refusingKnowledgeStore) UpdateUserDocument(
	_ context.Context, _ int64, _ string, _ gqlmodel.UpdateKnowledgeDocumentInput,
) (*gqlmodel.KnowledgeDocument, error) {
	return nil, s.err
}

func TestKnowledge_CreateDocument_AnswersAnUnstorableDocumentWithAClientError(t *testing.T) {
	knowledgeAnswerToAnUnstorableDocument(t, (*KnowledgeService).CreateDocument, `{"doc_type":"answer","content":"c","question":"q"}`)
}

func TestKnowledge_UpdateDocument_AnswersAnUnstorableDocumentWithAClientError(t *testing.T) {
	knowledgeAnswerToAnUnstorableDocument(t, (*KnowledgeService).UpdateDocument, `{"content":"c"}`)
}

func knowledgeAnswerToAnUnstorableDocument(t *testing.T, handler func(*KnowledgeService, *gin.Context), body string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	service := NewKnowledgeService(nil, refusingKnowledgeStore{
		err: fmt.Errorf("%w: answer document requires answer type", knowledgepkg.ErrInvalidDocument),
	})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("uid", uint64(7))
	c.Params = gin.Params{{Key: "id", Value: "doc"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/knowledge/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	handler(service, c)

	var resp struct {
		Status string `json:"status"`
		Code   string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	assert.Equal(t, http.StatusBadRequest, w.Code, "the caller sent a document the door refuses, not a server fault")
	assert.Equal(t, "Knowledge.InvalidRequest", resp.Code)
}

// recordingKnowledgeStore keeps what the door handed it, and hands nothing back once its context is done.
type recordingKnowledgeStore struct {
	knowledgepkg.KnowledgeStore
	contents []string
}

func (s *recordingKnowledgeStore) record(ctx context.Context, content string) (*gqlmodel.KnowledgeDocument, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.contents = append(s.contents, content)
	return &gqlmodel.KnowledgeDocument{ID: "doc", DocType: gqlmodel.KnowledgeDocTypeAnswer, Content: content}, nil
}

func (s *recordingKnowledgeStore) CreateDocument(
	ctx context.Context, _ int64, input gqlmodel.CreateKnowledgeDocumentInput,
) (*gqlmodel.KnowledgeDocument, error) {
	return s.record(ctx, input.Content)
}

func (s *recordingKnowledgeStore) UpdateUserDocument(
	ctx context.Context, _ int64, _ string, input gqlmodel.UpdateKnowledgeDocumentInput,
) (*gqlmodel.KnowledgeDocument, error) {
	return s.record(ctx, input.Content)
}

func TestKnowledge_CreateDocument_RefusesABlankContentAndStoresTheRestAsSent(t *testing.T) {
	knowledgeContentAtTheDoor(t, (*KnowledgeService).CreateDocument, http.StatusCreated,
		`{"doc_type":"answer","answer_type":"other","question":"q","content":%s}`)
}

func TestKnowledge_UpdateDocument_RefusesABlankContentAndStoresTheRestAsSent(t *testing.T) {
	knowledgeContentAtTheDoor(t, (*KnowledgeService).UpdateDocument, http.StatusOK, `{"content":%s}`)
}

func knowledgeContentAtTheDoor(t *testing.T, handler func(*KnowledgeService, *gin.Context), stored int, body string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name       string
		content    string
		wantStatus int
		wantStored []string
	}{
		{name: "a content of whitespace is refused before the store", content: " \n\t", wantStatus: http.StatusBadRequest},
		{name: "a padded content reaches the store as it was sent", content: "  22\n443\n", wantStatus: stored, wantStored: []string{"  22\n443\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingKnowledgeStore{}
			content, err := json.Marshal(tc.content)
			require.NoError(t, err)

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("uid", uint64(7))
			c.Params = gin.Params{{Key: "id", Value: "doc"}}
			c.Request = httptest.NewRequest(http.MethodPost, "/knowledge/", strings.NewReader(fmt.Sprintf(body, content)))
			c.Request.Header.Set("Content-Type", "application/json")

			handler(NewKnowledgeService(nil, store), c)

			assert.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			assert.Equal(t, tc.wantStored, store.contents)
		})
	}
}

type knowledgeEmbedder struct{ embedded []string }

func (e *knowledgeEmbedder) IsAvailable() bool { return true }

func (e *knowledgeEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.embedded = append(e.embedded, texts...)
	return [][]float32{{0.1, 0.2, 0.3}}, nil
}

func (e *knowledgeEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return []float32{0.1, 0.2, 0.3}, nil
}

type knowledgeQuerier struct {
	database.Querier
	writes []string
}

func (q *knowledgeQuerier) GetUserKnowledgeDocument(
	ctx context.Context, arg database.GetUserKnowledgeDocumentParams,
) (database.GetUserKnowledgeDocumentRow, error) {
	return database.GetUserKnowledgeDocumentRow{
		ID:        arg.Uuid,
		Document:  "nmap reports 22 and 443",
		Cmetadata: sql.NullString{String: `{"doc_type":"answer","user_id":7,"question":"q","answer_type":"other","manual":true}`, Valid: true},
	}, ctx.Err()
}

func (q *knowledgeQuerier) InsertKnowledgeDocument(
	ctx context.Context, arg database.InsertKnowledgeDocumentParams,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	q.writes = append(q.writes, "insert")
	if strings.ContainsRune(arg.Document.String, 0) {
		return "", &pq.Error{Code: "22021", Message: `invalid byte sequence for encoding "UTF8": 0x00`}
	}
	return arg.Uuid.String(), nil
}

func (q *knowledgeQuerier) UpdateKnowledgeDocument(
	ctx context.Context, arg database.UpdateKnowledgeDocumentParams,
) (database.UpdateKnowledgeDocumentRow, error) {
	if err := ctx.Err(); err != nil {
		return database.UpdateKnowledgeDocumentRow{}, err
	}
	q.writes = append(q.writes, "update")
	if strings.ContainsRune(arg.Document.String, 0) {
		return database.UpdateKnowledgeDocumentRow{},
			&pq.Error{Code: "22021", Message: `invalid byte sequence for encoding "UTF8": 0x00`}
	}
	return database.UpdateKnowledgeDocumentRow{
		ID: arg.Uuid.String, Document: arg.Document.String, Cmetadata: sql.NullString{String: string(arg.Cmetadata.RawMessage), Valid: true},
	}, nil
}

type knowledgePublisher struct{ announced int }

func (p *knowledgePublisher) KnowledgeDocumentCreated(context.Context, *gqlmodel.KnowledgeDocument) {
	p.announced++
}

func (p *knowledgePublisher) KnowledgeDocumentUpdated(context.Context, *gqlmodel.KnowledgeDocument) {
	p.announced++
}

func (p *knowledgePublisher) KnowledgeDocumentDeleted(context.Context, *gqlmodel.KnowledgeDocument) {
	p.announced++
}

func (p *knowledgePublisher) GetUserID() int64 { return 7 }

func (p *knowledgePublisher) SetUserID(int64) {}

func TestKnowledge_CreateDocument_RefusesANULByteBeforeEmbedding(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"in the content", `{"doc_type":"answer","answer_type":"other","content":"nmap\u0000","question":"q"}`},
		{"in the question", `{"doc_type":"answer","answer_type":"other","content":"nmap","question":"q\u0000"}`},
		{"in the description", `{"doc_type":"answer","answer_type":"other","content":"nmap","question":"q","description":"d\u0000"}`},
		{"in the code language", `{"doc_type":"code","content":"ls","question":"q","code_lang":"sh\u0000"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			knowledgeRefusesANULByte(t, (*KnowledgeService).CreateDocument, http.MethodPost, tt.body)
		})
	}
}

func TestKnowledge_UpdateDocument_RefusesANULByteBeforeEmbedding(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"in the content", `{"content":"nmap\u0000"}`},
		{"in the question", `{"content":"nmap","question":"q\u0000"}`},
		{"in the description", `{"content":"nmap","description":"d\u0000"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			knowledgeRefusesANULByte(t, (*KnowledgeService).UpdateDocument, http.MethodPut, tt.body)
		})
	}
}

func knowledgeRefusesANULByte(t *testing.T, handler func(*KnowledgeService, *gin.Context), method, body string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	embedder := &knowledgeEmbedder{}
	db := &knowledgeQuerier{}
	publisher := &knowledgePublisher{}
	service := NewKnowledgeService(nil, knowledgepkg.NewKnowledgeStore(db, nil, embedder,
		func(int64) subscriptions.KnowledgePublisher { return publisher }, 0))
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("uid", uint64(7))
	c.Set("prm", []string{"knowledge.create", "knowledge.edit"})
	c.Params = gin.Params{{Key: "id", Value: "doc-1"}}
	c.Request = httptest.NewRequest(method, "/knowledge/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	handler(service, c)

	var resp struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, "Knowledge.InvalidRequest", resp.Code)
	assert.Empty(t, embedder.embedded, "the embedder was paid for a document that cannot be stored")
	assert.Empty(t, db.writes)
	assert.Zero(t, publisher.announced)
}

// recordingDriver answers every statement with one row of zero and keeps what it was sent.
type recordingDriver struct {
	mx         *sync.Mutex
	statements *[]string
	args       *[][]driver.Value
}

func (d recordingDriver) Open(string) (driver.Conn, error) { return recordingConn(d), nil }

type recordingConn recordingDriver

func (c recordingConn) Prepare(query string) (driver.Stmt, error) {
	return recordingStmt{recordingDriver(c), query}, nil
}
func (c recordingConn) Close() error              { return nil }
func (c recordingConn) Begin() (driver.Tx, error) { return nil, driver.ErrSkip }

type recordingStmt struct {
	recordingDriver

	query string
}

func (s recordingStmt) Close() error  { return nil }
func (s recordingStmt) NumInput() int { return -1 }

func (s recordingStmt) Exec([]driver.Value) (driver.Result, error) { return driver.ResultNoRows, nil }

func (s recordingStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.mx.Lock()
	defer s.mx.Unlock()
	*s.statements = append(*s.statements, s.query)
	*s.args = append(*s.args, args)

	return &oneZeroRow{isLeft: true}, nil
}

type oneZeroRow struct{ isLeft bool }

func (r *oneZeroRow) Columns() []string { return []string{"count"} }
func (r *oneZeroRow) Close() error      { return nil }

func (r *oneZeroRow) Next(dest []driver.Value) error {
	if !r.isLeft {
		return io.EOF
	}
	r.isLeft = false
	dest[0] = int64(0)

	return nil
}

var recordingDrivers atomic.Int32

func listKnowledge(
	t *testing.T, privilege, query string, filters ...string,
) (*httptest.ResponseRecorder, []string, [][]driver.Value) {
	t.Helper()

	statements, args := &[]string{}, &[][]driver.Value{}
	name := fmt.Sprintf("recording-%d", recordingDrivers.Add(1))
	sql.Register(name, recordingDriver{mx: &sync.Mutex{}, statements: statements, args: args})
	sqlDB, err := sql.Open(name, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open("postgres", sqlDB)
	require.NoError(t, err)
	db.LogMode(false)

	target := "/knowledge/?page=1&pageSize=10&type=filter" + query
	for _, filter := range filters {
		target += "&filters[]=" + url.QueryEscape(filter)
	}
	c, w := newFlowFileTestContext(http.MethodGet, target, nil, []string{privilege}, 7, 0)

	NewKnowledgeService(db, nil).ListDocuments(c)

	return w, *statements, *args
}

func TestKnowledge_ListDocuments_RefusesAFilterValueItCannotApply(t *testing.T) {
	for _, tc := range []struct {
		name    string
		query   string
		filters []string
	}{
		{name: "text for an id", filters: []string{`{"field":"flow_id","value":"abc","operator":"="}`}},
		{name: "a fraction for an id", filters: []string{`{"field":"flow_id","value":7.9,"operator":"="}`}},
		{name: "a flag for an id", filters: []string{`{"field":"flow_id","value":true,"operator":"="}`}},
		{name: "text in a list of ids", filters: []string{`{"field":"flow_id","value":["abc"],"operator":"in"}`}},
		{name: "text for manual", filters: []string{`{"field":"manual","value":"abc","operator":"="}`}},
		{name: "a list for manual", filters: []string{`{"field":"manual","value":[true],"operator":"in"}`}},
		{name: "an order for manual", filters: []string{`{"field":"manual","value":true,"operator":"<"}`}},
		{name: "two fields refused", filters: []string{
			`{"field":"flow_id","value":"abc","operator":"="}`, `{"field":"manual","value":"abc","operator":"="}`,
		}},
		{name: "one field refused twice", filters: []string{
			`{"field":"flow_id","value":"abc","operator":"="}`, `{"field":"flow_id","value":"def","operator":"="}`,
		}},
		{name: "one refused beside a valid one", filters: []string{
			`{"field":"flow_id","value":"abc","operator":"="}`, `{"field":"doc_type","value":"guide"}`,
		}},
		{name: "a grouped list", query: "&group=doc_type", filters: []string{`{"field":"flow_id","value":"abc","operator":"="}`}},
		{name: "a grouped list, two refused", query: "&group=doc_type", filters: []string{
			`{"field":"flow_id","value":"abc","operator":"="}`, `{"field":"manual","value":"abc","operator":"="}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, statements, _ := listKnowledge(t, "knowledge.admin", tc.query, tc.filters...)

			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"code":"Filters.InvalidValue"`)
			assert.Empty(t, statements, "a refused filter has nothing to ask the database")
		})
	}
}

func TestKnowledge_ListDocuments_AppliesAFilterItCanRead(t *testing.T) {
	const (
		flowID = "(langchain_pg_embedding.cmetadata ->> 'flow_id')::bigint"
		manual = "(langchain_pg_embedding.cmetadata ->> 'manual')"
		userID = "(langchain_pg_embedding.cmetadata ->> 'user_id')::bigint"
	)
	placeholder := regexp.MustCompile(`\$\d+`)

	for _, tc := range []struct {
		name      string
		privilege string
		query     string
		filter    string
		want      []string
		wantArgs  []driver.Value
	}{
		{name: "an id", filter: `{"field":"flow_id","value":7,"operator":"="}`, want: []string{flowID + " = ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "an id written as text", filter: `{"field":"flow_id","value":"7","operator":"="}`, want: []string{flowID + " = ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "an id with no operator", filter: `{"field":"flow_id","value":"7"}`, want: []string{flowID + " = ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "another id", filter: `{"field":"flow_id","value":7,"operator":"!="}`, want: []string{flowID + " != ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "another id by not like", filter: `{"field":"flow_id","value":"7","operator":"not like"}`, want: []string{flowID + " != ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "a lower id", filter: `{"field":"flow_id","value":"7","operator":"<"}`, want: []string{flowID + " < ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "a higher id", filter: `{"field":"flow_id","value":7,"operator":">"}`, want: []string{flowID + " > ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "an id up to", filter: `{"field":"flow_id","value":7,"operator":"<="}`, want: []string{flowID + " <= ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "an id from", filter: `{"field":"flow_id","value":7,"operator":">="}`, want: []string{flowID + " >= ?"}, wantArgs: []driver.Value{int64(7)}},
		{name: "a list of ids", filter: `{"field":"flow_id","value":[7,8],"operator":"in"}`, want: []string{flowID + " IN (?,?)"}, wantArgs: []driver.Value{int64(7), int64(8)}},
		{name: "a list of ids written as text", filter: `{"field":"flow_id","value":["7"],"operator":"in"}`, want: []string{flowID + " IN (?)"}, wantArgs: []driver.Value{int64(7)}},
		{name: "a list of ids left out", filter: `{"field":"flow_id","value":[7,8],"operator":"not like"}`, want: []string{flowID + " NOT IN (?,?)"}, wantArgs: []driver.Value{int64(7), int64(8)}},
		{name: "manual", filter: `{"field":"manual","value":true,"operator":"="}`, want: []string{manual + " = 'true'"}},
		{name: "manual written as text", filter: `{"field":"manual","value":"true","operator":"="}`, want: []string{manual + " = 'true'"}},
		{name: "not manual", filter: `{"field":"manual","value":false,"operator":"="}`, want: []string{manual + " IS DISTINCT FROM 'true'"}},
		{name: "manual negated", filter: `{"field":"manual","value":true,"operator":"!="}`, want: []string{manual + " IS DISTINCT FROM 'true'"}},
		{name: "not manual negated", filter: `{"field":"manual","value":false,"operator":"not like"}`, want: []string{manual + " = 'true'"}},
		{name: "a grouped list", query: "&group=doc_type", filter: `{"field":"flow_id","value":7,"operator":"="}`, want: []string{flowID + " = ?"}, wantArgs: []driver.Value{int64(7)}},
		{
			name:      "the owner of a document stays inside the caller's own",
			privilege: "knowledge.view",
			filter:    `{"field":"user_id","value":"8","operator":"="}`,
			want:      []string{userID + " = ?) AND (" + userID + " = ?"},
			wantArgs:  []driver.Value{int64(7), int64(8)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			privilege := tc.privilege
			if privilege == "" {
				privilege = "knowledge.admin"
			}

			w, statements, args := listKnowledge(t, privilege, tc.query, tc.filter)

			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Len(t, statements, 2, "the total and the page")
			for i, statement := range statements {
				for _, want := range tc.want {
					assert.Contains(t, placeholder.ReplaceAllString(statement, "?"), want)
				}
				assert.Subset(t, args[i], tc.wantArgs)
			}
		})
	}
}
