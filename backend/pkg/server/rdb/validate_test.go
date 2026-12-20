package rdb

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func bindRaw(raw string) error {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/things/?"+raw, nil)

	var q TableQuery
	return c.ShouldBindQuery(&q)
}

func filterParam(body string) string {
	return "type=filter&page=1&pageSize=10&filters[]=" + url.QueryEscape(body)
}

func TestValidate_TableQuery_BindsWhatItDocumentsAsOptional(t *testing.T) {
	for name, raw := range map[string]string{
		"filter without an operator": filterParam(`{"field":"title","value":"alpha"}`),
		"sort without an order":      "type=sort&page=1&pageSize=10&sort[]=" + url.QueryEscape(`{"prop":"title"}`),
	} {
		assert.NoError(t, bindRaw(raw), name)
	}
}

func TestValidate_TableQuery_RefusesAFilterItCannotApplyAsWritten(t *testing.T) {
	cases := map[string]string{
		"in with a single value":      `{"field":"status","value":"running","operator":"in"}`,
		"an empty list":               `{"field":"status","value":[],"operator":"in"}`,
		"an object value":             `{"field":"status","value":{"a":1},"operator":"="}`,
		"a list holding an object":    `{"field":"status","value":[{"a":1}],"operator":"in"}`,
		"an operator outside the set": `{"field":"status","value":"x","operator":"~"}`,
	}
	for name, body := range cases {
		assert.Error(t, bindRaw(filterParam(body)), name)
	}
	for _, op := range []string{"<", "<=", ">=", ">"} {
		assert.Error(t, bindRaw(filterParam(fmt.Sprintf(`{"field":"id","value":[1,2],"operator":%q}`, op))), "a list compared with %s", op)
	}

	for _, op := range []string{"=", "!=", "like", "not like", "in"} {
		assert.NoError(t, bindRaw(filterParam(fmt.Sprintf(`{"field":"status","value":["running"],"operator":%q}`, op))), op)
	}
}
