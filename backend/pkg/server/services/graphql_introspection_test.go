package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

func introspectionListChain(depth int) string {
	return strings.Repeat("fields { type { ofType { ofType { ", depth) + "name" + strings.Repeat(" } } } }", depth)
}

// graphql-js getIntrospectionQuery({ typeDepth: 20 }), whitespace aside.
func standardIntrospectionQuery() string {
	return `query IntrospectionQuery { __schema {
		queryType { name kind } mutationType { name kind } subscriptionType { name kind }
		types { ...FullType }
		directives { name description locations args { ...InputValue } } } }
	fragment FullType on __Type { kind name description
		fields(includeDeprecated: true) { name description args { ...InputValue } type { ...TypeRef }
			isDeprecated deprecationReason }
		inputFields { ...InputValue }
		interfaces { ...TypeRef }
		enumValues(includeDeprecated: true) { name description isDeprecated deprecationReason }
		possibleTypes { ...TypeRef } }
	fragment InputValue on __InputValue { name description type { ...TypeRef } defaultValue }
	fragment TypeRef on __Type { kind name ` +
		strings.Repeat("ofType { name kind ", 20) + strings.Repeat("} ", 20) + "}"
}

func TestGraphqlIntrospection_IntrospectionDepthLimit_BoundsTheListsOfOnePath(t *testing.T) {
	const threeOfDepth = "operation nests 3 introspection lists, which exceeds the limit of 2"
	svc := newBareGraphql(t)

	for _, tc := range []struct {
		name        string
		query       string
		wantRefusal string
	}{
		{"the standard introspection query is served", standardIntrospectionQuery(), ""},
		{"a chain of exactly the limit is served", `{ __schema { types { ` + introspectionListChain(2) + ` } } }`, ""},
		{"sibling paths are measured apart",
			`{ __type(name: "Query") { fields { type { fields { name } } } interfaces { fields { name } } } }`, ""},
		{"a type walked down ofType alone is served",
			`{ __type(name: "Query") { ` + strings.Repeat("ofType { ", 30) + "name" + strings.Repeat(" }", 30) + ` } }`, ""},
		{"one list past the limit is refused", `{ __schema { types { ` + introspectionListChain(3) + ` } } }`, threeOfDepth},
		{"a chain below __type is refused", `{ __type(name: "Query") { ` + introspectionListChain(3) + ` } }`, threeOfDepth},
		{"a chain that doubles the answer per level is refused at its depth",
			`{ __schema { types { ` + introspectionListChain(14) + ` } } }`,
			"operation nests 14 introspection lists, which exceeds the limit of 2"},
		{"each of the four list fields counts",
			`{ __type(name: "Query") { fields { type { interfaces { possibleTypes { inputFields { name } } } } } } }`,
			"operation nests 4 introspection lists, which exceeds the limit of 2"},
		{"an alias does not hide a list",
			`{ __type(name: "Query") { a: fields { type { b: fields { type { c: fields { name } } } } } } }`, threeOfDepth},
		{"a chain through named fragments is refused",
			`{ __schema { types { ...A } } } fragment A on __Type { fields { type { ...B } } }
			fragment B on __Type { interfaces { ...C } } fragment C on __Type { possibleTypes { name } }`, threeOfDepth},
		{"a fragment spread below a list adds to it",
			`{ __type(name: "Query") { ...A fields { type { ...A } } } }
			fragment A on __Type { fields { type { fields { name } } } }`, threeOfDepth},
		{"a chain through inline fragments is refused",
			`{ __type(name: "Query") { ... on __Type { fields { type { ... { interfaces { ... on __Type { possibleTypes { name } } } } } } } } }`,
			threeOfDepth},
		{"__schema behind a fragment on the root is measured",
			`{ ...Q } fragment Q on Query { ... on Query { __schema { types { ` + introspectionListChain(3) + ` } } } }`, threeOfDepth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := postGraphql(t, svc, map[string]any{"query": tc.query})

			if tc.wantRefusal == "" {
				require.Equal(t, http.StatusOK, status)
				assert.Empty(t, answer.Errors)
				assert.NotEmpty(t, answer.Data)
				return
			}
			require.Equal(t, http.StatusUnprocessableEntity, status)
			assert.Nil(t, answer.Data)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "COMPLEXITY_LIMIT_EXCEEDED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, tc.wantRefusal, answer.Errors[0].Message)
		})
	}

	t.Run("a WebSocket subscribe past the limit is refused", func(t *testing.T) {
		answer := subscribeGraphqlSocket(t, `{ __schema { types { `+introspectionListChain(3)+` } } }`)

		assert.Nil(t, answer.Data)
		require.Len(t, answer.Errors, 1)
		assert.Equal(t, "COMPLEXITY_LIMIT_EXCEEDED", answer.Errors[0].Extensions["code"])
		assert.Equal(t, threeOfDepth, answer.Errors[0].Message)
	})
}

func nestedIntrospectionFragments(depth int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{ __type(name: "Query") { ...T%d } } fragment T0 on __Type { name }`, depth)
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, " fragment T%d on __Type { a: fields { type { ...T%d } } b: interfaces { ...T%d } }", i, i-1, i-1)
	}
	return b.String()
}

func nestedRootFragments(depth int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{ ...Q%d } fragment Q0 on Query { __schema { types { %s } } }", depth, introspectionListChain(3))
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, " fragment Q%d on Query { ...Q%d ... on Query { ...Q%d } }", i, i-1, i-1)
	}
	return b.String()
}

func TestGraphqlIntrospection_IntrospectionDepthLimit_WalksEachFragmentOnce(t *testing.T) {
	svc := newBareGraphql(t)

	for _, tc := range []struct {
		name        string
		query       string
		wantRefusal string
	}{
		{"40 fragments, each spread twice, below __type", nestedIntrospectionFragments(40),
			"operation nests 40 introspection lists, which exceeds the limit of 2"},
		{"40 fragments, each spread twice, above __schema", nestedRootFragments(40),
			"operation nests 3 introspection lists, which exceeds the limit of 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := graphqlPost(t, map[string]any{"query": tc.query})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- serveGraphql(svc, req) }()

			select {
			case w := <-done:
				require.Equal(t, http.StatusUnprocessableEntity, w.Code)
				answer := answerOf(t, w)
				require.Len(t, answer.Errors, 1)
				assert.Equal(t, tc.wantRefusal, answer.Errors[0].Message)
			case <-time.After(10 * time.Second):
				t.Fatal("the operation was not answered within 10s")
			}
		})
	}
}

func TestGraphqlIntrospection_IntrospectionDepthLimit_CountsOnlyBelowIntrospection(t *testing.T) {
	const lists = "fields { interfaces { possibleTypes { name } } }"

	for _, tc := range []struct {
		name        string
		query       string
		wantRefused bool
	}{
		{"fields of the same names in the schema are not lists of introspection", "{ " + lists + " }", false},
		{"the same selection below __schema is", "{ __schema { types { " + lists + " } } }", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := parser.ParseQuery(&ast.Source{Input: tc.query})
			require.NoError(t, err)

			refusal := introspectionDepthLimit{}.MutateOperationContext(context.Background(),
				&graphql.OperationContext{Operation: doc.Operations[0]})

			assert.Equal(t, tc.wantRefused, refusal != nil)
		})
	}
}
