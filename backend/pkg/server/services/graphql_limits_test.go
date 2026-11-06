package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"pentagi/pkg/graph"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/formatter"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"
)

func graphqlPost(t *testing.T, body map[string]any) *http.Request {
	t.Helper()

	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")

	return req
}

func answerOf(t *testing.T, w *httptest.ResponseRecorder) gqlAnswer {
	t.Helper()

	var answer gqlAnswer
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer), w.Body.String())
	return answer
}

func postGraphql(t *testing.T, svc *GraphqlService, body map[string]any) (int, gqlAnswer) {
	t.Helper()

	w := serveGraphql(svc, graphqlPost(t, body))

	return w.Code, answerOf(t, w)
}

func aliasedTypenames(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, " %s%d: __typename", prefix, i)
	}
	return b.String()
}

func TestGraphqlLimits_QueryShapeLimit_RefusesAQueryPastTheTokenLimit(t *testing.T) {
	const limit = 2000
	atLimit := "{" + aliasedTypenames("a", (limit-2)/3) + " }"
	pastLimit := "query " + atLimit

	t.Run("a query of exactly the limit is served", func(t *testing.T) {
		status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": atLimit})

		require.Equal(t, http.StatusOK, status)
		assert.Empty(t, answer.Errors)
		assert.Len(t, answer.Data, (limit-2)/3)
	})

	t.Run("one token past the limit is refused before it is parsed", func(t *testing.T) {
		status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": pastLimit})

		require.Equal(t, http.StatusUnprocessableEntity, status)
		assert.Nil(t, answer.Data)
		require.Len(t, answer.Errors, 1)
		assert.Equal(t, "GRAPHQL_PARSE_FAILED", answer.Errors[0].Extensions["code"])
		assert.Equal(t, "query exceeds 2000 tokens", answer.Errors[0].Message)
	})

	t.Run("a persisted query is measured after it is looked up", func(t *testing.T) {
		svc := newBareGraphql(t)
		hash := sha256.Sum256([]byte(pastLimit))
		persisted := map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": hex.EncodeToString(hash[:])}}

		for _, body := range []map[string]any{
			{"query": pastLimit, "extensions": persisted},
			{"extensions": persisted},
		} {
			status, answer := postGraphql(t, svc, body)

			require.Equal(t, http.StatusUnprocessableEntity, status)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "GRAPHQL_PARSE_FAILED", answer.Errors[0].Extensions["code"])
		}
	})
}

func commentedTypename(size int) string {
	const query = "{ __typename } # "
	return query + strings.Repeat("x", size-len(query))
}

func TestGraphqlLimits_QueryLengthLimit_RefusesAQueryPastTheByteLimit(t *testing.T) {
	const limit = 256 << 10
	const refusal = "query exceeds 262144 bytes"

	for _, tc := range []struct {
		name        string
		query       string
		wantRefusal bool
	}{
		{"a query of exactly the limit is served", commentedTypename(limit), false},
		{"one byte of a comment past the limit is refused", commentedTypename(limit + 1), true},
		{"one byte of blanks past the limit is refused", "{ __typename }" + strings.Repeat(" ", limit+1-14), true},
		{"one byte of a string past the limit is refused",
			`{ __type(name: "` + strings.Repeat("x", limit+1-len(`{ __type(name: "") { name } }`)) + `") { name } }`, true},
		{"a text past the limit is refused before it is parsed", "{ # " + strings.Repeat("x", limit+1-4), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": tc.query})

			if !tc.wantRefusal {
				require.Equal(t, http.StatusOK, status)
				assert.Empty(t, answer.Errors)
				assert.JSONEq(t, `"Query"`, string(answer.Data["__typename"]))
				return
			}
			require.Equal(t, http.StatusUnprocessableEntity, status)
			assert.Nil(t, answer.Data)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "GRAPHQL_PARSE_FAILED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, refusal, answer.Errors[0].Message)
		})
	}

	t.Run("a GET past the limit is refused", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/graphql?query="+url.QueryEscape(commentedTypename(limit+1)), nil)

		w := serveGraphql(newBareGraphql(t), req)

		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		answer := answerOf(t, w)
		require.Len(t, answer.Errors, 1)
		assert.Equal(t, refusal, answer.Errors[0].Message)
	})

	t.Run("a WebSocket subscribe past the limit is refused", func(t *testing.T) {
		answer := subscribeGraphqlSocket(t, commentedTypename(limit+1))

		assert.Nil(t, answer.Data)
		require.Len(t, answer.Errors, 1)
		assert.Equal(t, "GRAPHQL_PARSE_FAILED", answer.Errors[0].Extensions["code"])
		assert.Equal(t, refusal, answer.Errors[0].Message)
	})
}

func TestGraphqlLimits_QueryLengthLimit_StandsBeforeThePersistedQueryCache(t *testing.T) {
	const limit = 256 << 10
	persistedQuery := func(query string) map[string]any {
		hash := sha256.Sum256([]byte(query))
		return map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": hex.EncodeToString(hash[:])}}
	}

	t.Run("a text past the limit is not kept", func(t *testing.T) {
		svc := newBareGraphql(t)
		query := commentedTypename(limit + 1)

		status, answer := postGraphql(t, svc, map[string]any{"query": query, "extensions": persistedQuery(query)})

		require.Equal(t, http.StatusUnprocessableEntity, status)
		require.Len(t, answer.Errors, 1)
		assert.Equal(t, "query exceeds 262144 bytes", answer.Errors[0].Message)

		_, answer = postGraphql(t, svc, map[string]any{"extensions": persistedQuery(query)})

		require.Len(t, answer.Errors, 1)
		assert.Equal(t, "PERSISTED_QUERY_NOT_FOUND", answer.Errors[0].Extensions["code"])
	})

	t.Run("a text of exactly the limit is kept and served by its hash", func(t *testing.T) {
		svc := newBareGraphql(t)
		query := commentedTypename(limit)

		for _, body := range []map[string]any{
			{"query": query, "extensions": persistedQuery(query)},
			{"extensions": persistedQuery(query)},
		} {
			status, answer := postGraphql(t, svc, body)

			require.Equal(t, http.StatusOK, status)
			assert.Empty(t, answer.Errors)
			assert.JSONEq(t, `"Query"`, string(answer.Data["__typename"]))
		}
	})
}

func TestGraphqlLimits_QueryShapeLimit_BoundsTheFieldPairsValidationCompares(t *testing.T) {
	atLimit := "{" + strings.Repeat(" __typename", 45) + ` __type(name: "Query") {` + strings.Repeat(" name", 5) + " } }"
	typeNames := `__type(name: "Query") {` + strings.Repeat(" name", 32) + " }"
	inlineTypenames := " ... on Query {" + strings.Repeat(" __typename", 23) + " }"

	for _, tc := range []struct {
		name        string
		query       string
		wantMessage string
	}{
		{"990 and 10 pairs, exactly the limit, are served", atLimit, ""},
		{"one pair past the limit is refused", strings.TrimSuffix(atLimit, "}") + "__schema { __typename __typename } }",
			"query repeats fields in 1001 pairs, more than the limit of 1000"},
		{"fields under repeated parents are counted together", "{ " + typeNames + " " + typeNames + " }",
			"query repeats fields in 2017 pairs, more than the limit of 1000"},
		{"fields in sibling and nested inline fragments are counted with their parent's",
			"{" + strings.Repeat(" __typename", 23) + inlineTypenames + " ... on Query {" + inlineTypenames + " } }",
			"query repeats fields in 2346 pairs, more than the limit of 1000"},
		{"an aliased field's selections merge across inline fragments at any depth",
			`{ a: __type(name: "Query") { ... on __Type {` + strings.Repeat(" name", 32) + " } } ... { a: " + typeNames + " } }",
			"query repeats fields in 2017 pairs, more than the limit of 1000"},
		{"distinct aliases of one field are not repeats", "{" + aliasedTypenames("a", 46) + " }", ""},
		{"repeats inside a named fragment are counted",
			"{ ...F } fragment F on Query {" + strings.Repeat(" __typename", 46) + " }",
			"query repeats fields in 1035 pairs, more than the limit of 1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": tc.query})

			if tc.wantMessage == "" {
				require.Equal(t, http.StatusOK, status)
				assert.Empty(t, answer.Errors)
				return
			}
			require.Equal(t, http.StatusUnprocessableEntity, status)
			assert.Nil(t, answer.Data)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "GRAPHQL_VALIDATION_FAILED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, tc.wantMessage, answer.Errors[0].Message)
		})
	}
}

func TestGraphqlLimits_ComplexityLimit_CountsIntrospection(t *testing.T) {
	const fragment = "fragment T on __Schema {"
	hundred := fragment + aliasedTypenames("t", 100) + " }"
	schemaField := "s: __schema {" + strings.Repeat(" ...T", 199) + " }"

	for _, tc := range []struct {
		name       string
		rootFields int
		wantStatus int
	}{
		{"an operation of exactly the limit is served", 99, http.StatusOK},
		{"one past the limit is refused", 100, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := "{ " + schemaField + aliasedTypenames("x", tc.rootFields) + " } " + hundred

			status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": query})

			require.Equal(t, tc.wantStatus, status)
			if tc.wantStatus == http.StatusOK {
				assert.Empty(t, answer.Errors)
				return
			}
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "COMPLEXITY_LIMIT_EXCEEDED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, "operation has complexity 20001, which exceeds the limit of 20000", answer.Errors[0].Message)
		})
	}
}

func flowsAlias(alias, items string) string {
	return fmt.Sprintf(" %s: flows { %s }", alias, items)
}

func aliasedFlows(n int, items string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(flowsAlias(fmt.Sprintf("f%d", i), items))
	}
	return b.String()
}

func aliasedTerminals(from, to int) string {
	var b strings.Builder
	for i := from; i < to; i++ {
		fmt.Fprintf(&b, " t%d: terminals { id }", i)
	}
	return b.String()
}

func TestGraphqlLimits_ComplexityLimit_BoundsTheCopiesAliasesMakeOfOneField(t *testing.T) {
	const threeTerminals = "t0: terminals { id } t1: terminals { id } t2: terminals { id }"

	for _, tc := range []struct {
		name        string
		query       string
		wantMessage string
	}{
		{"ten aliases of one list are served", "{" + aliasedFlows(10, "terminals { id }") + " }", ""},
		{"an eleventh alias is refused", "{" + aliasedFlows(11, "terminals { id }") + " }",
			"operation resolves one field 11 times through aliases, which exceeds the limit of 10"},
		{"aliases multiply down the tree", "{" + aliasedFlows(4, threeTerminals) + " }",
			"operation resolves one field 12 times through aliases, which exceeds the limit of 10"},
		{"a fragment spread under aliases multiplies with them",
			"{" + aliasedFlows(4, "...T") + " } fragment T on Flow { " + threeTerminals + " }",
			"operation resolves one field 12 times through aliases, which exceeds the limit of 10"},
		{"aliases in sibling and nested inline fragments count with their parent's",
			"{" + aliasedFlows(9, "terminals { id }") +
				" ... {" + flowsAlias("f8", "terminals { id }") + flowsAlias("x", "terminals { id }") + " }" +
				" ... { ... {" + flowsAlias("f8", "terminals { id }") + flowsAlias("y", "terminals { id }") + " } } }",
			"operation resolves one field 11 times through aliases, which exceeds the limit of 10"},
		{"one alias's subselections merge across inline fragments",
			"{" + flowsAlias("a", aliasedTerminals(0, 6)) + " ... {" + flowsAlias("a", aliasedTerminals(6, 12)) + " } }",
			"operation resolves one field 12 times through aliases, which exceeds the limit of 10"},
		{"an inline fragment under aliases multiplies with them",
			"{" + aliasedFlows(4, "... on Flow { "+threeTerminals+" }") + " }",
			"operation resolves one field 12 times through aliases, which exceeds the limit of 10"},
		{"one alias repeated is one copy", "{" + aliasedFlows(6, "terminals { id } terminals { id }") + " }", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": tc.query})

			if tc.wantMessage == "" {
				require.Equal(t, http.StatusOK, status)
				for _, refusal := range answer.Errors {
					assert.NotEqual(t, "COMPLEXITY_LIMIT_EXCEEDED", refusal.Extensions["code"], refusal.Message)
				}
				return
			}
			require.Equal(t, http.StatusUnprocessableEntity, status)
			assert.Nil(t, answer.Data)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "COMPLEXITY_LIMIT_EXCEEDED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, tc.wantMessage, answer.Errors[0].Message)
		})
	}
}

func nestedTypeFragments(depth int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{ __type(name: "Query") { ...T%d } } fragment T0 on __Type { name }`, depth)
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, " fragment T%d on __Type { a: ofType { ...T%d } b: ofType { ...T%d } }", i, i-1, i-1)
	}
	return b.String()
}

func TestGraphqlLimits_ComplexityLimit_PricesNestedFragmentsWithoutExpandingThem(t *testing.T) {
	for _, tc := range []struct {
		name        string
		depth       int
		wantMessage string
	}{
		{"a depth priced under the limit is served", 12, ""},
		{"the next depth is refused at its price", 13, "operation has complexity 24575, which exceeds the limit of 20000"},
		{"a depth that doubles past any budget is priced in time", 40,
			"operation has complexity 3298534883327, which exceeds the limit of 20000"},
		{"a price past the largest integer stays at it", 70,
			"operation has complexity 9223372036854775807, which exceeds the limit of 20000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newBareGraphql(t)
			req := graphqlPost(t, map[string]any{"query": nestedTypeFragments(tc.depth)})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- serveGraphql(svc, req) }()

			var w *httptest.ResponseRecorder
			select {
			case w = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the operation was not priced within 10s")
			}

			answer := answerOf(t, w)
			if tc.wantMessage == "" {
				require.Equal(t, http.StatusOK, w.Code)
				assert.Empty(t, answer.Errors)
				return
			}
			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "COMPLEXITY_LIMIT_EXCEEDED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, tc.wantMessage, answer.Errors[0].Message)
		})
	}
}

func shippedOperations(t *testing.T) (graphql.ExecutableSchema, *ast.QueryDocument) {
	t.Helper()

	raw, err := os.ReadFile("../../../../frontend/graphql-schema.graphql")
	require.NoError(t, err)
	doc, err := parser.ParseQuery(&ast.Source{Input: string(raw)})
	require.NoError(t, err)

	return graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}), doc
}

func selectionSetsOf(doc *ast.QueryDocument, set ast.SelectionSet, used map[string]*ast.FragmentDefinition) int {
	sets := 1
	for _, selection := range set {
		switch s := selection.(type) {
		case *ast.Field:
			if len(s.SelectionSet) > 0 {
				sets += selectionSetsOf(doc, s.SelectionSet, used)
			}
		case *ast.InlineFragment:
			sets += selectionSetsOf(doc, s.SelectionSet, used)
		case *ast.FragmentSpread:
			if _, seen := used[s.Name]; !seen {
				used[s.Name] = doc.Fragments.ForName(s.Name)
				sets += selectionSetsOf(doc, used[s.Name].SelectionSet, used)
			}
		}
	}
	return sets
}

func TestGraphqlLimits_Limits_AdmitEveryShippedFrontendOperation(t *testing.T) {
	schema, doc := shippedOperations(t)
	require.NotEmpty(t, doc.Operations)

	for _, operation := range doc.Operations {
		used := map[string]*ast.FragmentDefinition{}
		apolloTypenames := selectionSetsOf(doc, operation.SelectionSet, used)
		sent := &ast.QueryDocument{Operations: ast.OperationList{operation}}
		for _, fragment := range used {
			sent.Fragments = append(sent.Fragments, fragment)
		}
		require.Empty(t, validator.ValidateWithRules(schema.Schema(), sent, nil), operation.Name)
		var text bytes.Buffer
		formatter.NewFormatter(&text).FormatQueryDocument(sent)

		assert.False(t, exceedsTokens(text.String(), maxGraphqlQueryTokens-apolloTypenames),
			"%s is longer than the token limit", operation.Name)
		assert.Zero(t, repeatedFieldPairs(sent), "%s repeats a field", operation.Name)
		walker := complexityWalker{fragments: map[string]int{}}
		assert.LessOrEqual(t, walker.selectionSet(operation.SelectionSet)+apolloTypenames, maxGraphqlComplexity,
			"%s is priced past the complexity limit", operation.Name)
		assert.LessOrEqual(t, fieldCopies([]ast.SelectionSet{operation.SelectionSet}), maxGraphqlFieldCopies,
			"%s resolves a field more times than aliases may", operation.Name)
		assert.Nil(t, introspectionDepthLimit{}.MutateOperationContext(context.Background(),
			&graphql.OperationContext{Operation: operation}), operation.Name)
	}
}

func nestedQueryFragments(depth int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{ ...Q%d } fragment Q0 on Query { a: __schema { __typename } }", depth)
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, " fragment Q%d on Query { ...Q%d ... on Query { ...Q%d } }", i, i-1, i-1)
	}
	return b.String()
}

func TestGraphqlLimits_SchemaSelectionLimit_AllowsOneSchemaPerOperation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		query      string
		wantStatus int
	}{
		{"one __schema is served", `{ a: __schema { __typename } }`, http.StatusOK},
		{"the same key twice merges into one", `{ a: __schema { __typename } a: __schema { __typename } }`, http.StatusOK},
		{"a fragment spread twice is still one __schema",
			`{ ...Q ...Q } fragment Q on Query { a: __schema { __typename } }`, http.StatusOK},
		{"a second one is refused",
			`{ a: __schema { __typename } b: __schema { __typename } }`, http.StatusUnprocessableEntity},
		{"a second one through a fragment is refused",
			`{ a: __schema { __typename } ...Q } fragment Q on Query { ... on Query { b: __schema { __typename } } }`,
			http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, answer := postGraphql(t, newBareGraphql(t), map[string]any{"query": tc.query})

			require.Equal(t, tc.wantStatus, status)
			if tc.wantStatus == http.StatusOK {
				assert.Empty(t, answer.Errors)
				return
			}
			assert.Nil(t, answer.Data)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "GRAPHQL_VALIDATION_FAILED", answer.Errors[0].Extensions["code"])
			assert.Equal(t, "an operation may select __schema only once", answer.Errors[0].Message)
		})
	}
}

func TestGraphqlLimits_SchemaSelectionLimit_WalksEachFragmentOnce(t *testing.T) {
	svc := newBareGraphql(t)
	req := graphqlPost(t, map[string]any{"query": nestedQueryFragments(40)})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serveGraphql(svc, req) }()

	var w *httptest.ResponseRecorder
	select {
	case w = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the operation was not answered within 10s")
	}

	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	answer := answerOf(t, w)
	require.Len(t, answer.Errors, 1)
	assert.Equal(t, "COMPLEXITY_LIMIT_EXCEEDED", answer.Errors[0].Extensions["code"])
}
