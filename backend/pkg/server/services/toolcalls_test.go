package services

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/jinzhu/gorm"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingDriver struct {
	statements *atomic.Int32
	code       pq.ErrorCode
}

func (d failingDriver) Open(string) (driver.Conn, error) { return failingConn(d), nil }

type failingConn failingDriver

func (c failingConn) Prepare(string) (driver.Stmt, error) { return failingStmt(c), nil }
func (c failingConn) Close() error                        { return nil }
func (c failingConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

type failingStmt failingConn

func (s failingStmt) Close() error  { return nil }
func (s failingStmt) NumInput() int { return -1 }

func (s failingStmt) Exec([]driver.Value) (driver.Result, error) {
	s.statements.Add(1)

	return nil, &pq.Error{Code: s.code}
}

func (s failingStmt) Query([]driver.Value) (driver.Rows, error) {
	s.statements.Add(1)

	return nil, &pq.Error{Code: s.code}
}

var failingDrivers atomic.Int32

func openFailingDB(t *testing.T, code pq.ErrorCode) (*gorm.DB, *atomic.Int32) {
	t.Helper()

	statements := &atomic.Int32{}
	name := fmt.Sprintf("failing-%d", failingDrivers.Add(1))
	sql.Register(name, failingDriver{code: code, statements: statements})
	sqlDB, err := sql.Open(name, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	db, err := gorm.Open("postgres", sqlDB)
	require.NoError(t, err)
	db.LogMode(false)

	return db, statements
}

func TestToolcalls_GetFlowToolcalls_AnswersAFailedStatementByItsCauseAndDoesNotSendItAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		target   string
		code     pq.ErrorCode
		wantCode int
	}{
		{"a plain list that timed out", "/flows/1/toolcalls/?page=1&pageSize=10&type=init", "57014", http.StatusGatewayTimeout},
		{"a grouped list that timed out", "/flows/1/toolcalls/?page=1&pageSize=10&type=init&group=status", "57014",
			http.StatusGatewayTimeout},
		{"a plain list with a value that does not fit", "/flows/1/toolcalls/?page=1&pageSize=10&type=init", "22P02",
			http.StatusBadRequest},
		{"a grouped list with a value that does not fit", "/flows/1/toolcalls/?page=1&pageSize=10&type=init&group=status",
			"22P02", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, statements := openFailingDB(t, tc.code)
			c, w := newFlowFileTestContext(http.MethodGet, tc.target, nil, []string{"toolcalls.view"}, 42, 1)

			NewToolcallService(db).GetFlowToolcalls(c)

			assert.Equal(t, tc.wantCode, w.Code, w.Body.String())
			assert.Equal(t, int32(1), statements.Load())
		})
	}
}
