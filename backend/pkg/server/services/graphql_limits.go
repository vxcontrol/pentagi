package services

import (
	"context"
	"math"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
)

const (
	maxGraphqlQueryBytes         = 256 << 10
	maxGraphqlQueryTokens        = 2000
	maxGraphqlRepeatedFieldPairs = 1000
	maxGraphqlComplexity         = 20000
	maxGraphqlFieldCopies        = 10
	gqlCodeComplexityLimit       = "COMPLEXITY_LIMIT_EXCEEDED"
)

func init() {
	errcode.RegisterErrorType(gqlCodeComplexityLimit, errcode.KindProtocol)
}

type queryLengthLimit struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationParameterMutator
} = queryLengthLimit{}

func (queryLengthLimit) ExtensionName() string { return "QueryLengthLimit" }

func (queryLengthLimit) Validate(graphql.ExecutableSchema) error { return nil }

func (queryLengthLimit) MutateOperationParameters(_ context.Context, params *graphql.RawParams) *gqlerror.Error {
	if len(params.Query) <= maxGraphqlQueryBytes {
		return nil
	}

	err := gqlerror.Errorf("query exceeds %d bytes", maxGraphqlQueryBytes)
	errcode.Set(err, errcode.ParseFailed)
	return err
}

// queryShapeLimit runs before gqlgen validates the query, whose overlapping-field
// check compares every pair of same-named fields merging into one response field.
type queryShapeLimit struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationParameterMutator
} = queryShapeLimit{}

func (queryShapeLimit) ExtensionName() string { return "QueryShapeLimit" }

func (queryShapeLimit) Validate(graphql.ExecutableSchema) error { return nil }

func (queryShapeLimit) MutateOperationParameters(_ context.Context, params *graphql.RawParams) *gqlerror.Error {
	if exceedsTokens(params.Query, maxGraphqlQueryTokens) {
		err := gqlerror.Errorf("query exceeds %d tokens", maxGraphqlQueryTokens)
		errcode.Set(err, errcode.ParseFailed)
		return err
	}

	doc, err := parser.ParseQuery(&ast.Source{Input: params.Query})
	if err != nil {
		return nil
	}
	if pairs := repeatedFieldPairs(doc); pairs > maxGraphqlRepeatedFieldPairs {
		err := gqlerror.Errorf("query repeats fields in %d pairs, more than the limit of %d",
			pairs, maxGraphqlRepeatedFieldPairs)
		errcode.Set(err, errcode.ValidationFailed)
		return err
	}
	return nil
}

func exceedsTokens(query string, limit int) bool {
	lex := lexer.New(&ast.Source{Input: query})
	for count := 0; ; count++ {
		token, err := lex.ReadToken()
		if err != nil || token.Kind == lexer.EOF {
			return false
		}
		if count == limit {
			return true
		}
	}
}

func repeatedFieldPairs(doc *ast.QueryDocument) int {
	var pairs int
	for _, operation := range doc.Operations {
		pairs = saturatingAdd(pairs, mergedFieldPairs([]ast.SelectionSet{operation.SelectionSet}))
	}
	for _, fragment := range doc.Fragments {
		pairs = saturatingAdd(pairs, mergedFieldPairs([]ast.SelectionSet{fragment.SelectionSet}))
	}
	return pairs
}

func mergedFieldPairs(sets []ast.SelectionSet) int {
	counts := map[string]int{}
	children := map[string][]ast.SelectionSet{}
	var collect func(ast.SelectionSet)
	collect = func(set ast.SelectionSet) {
		for _, selection := range set {
			switch s := selection.(type) {
			case *ast.Field:
				counts[s.Alias]++
				if len(s.SelectionSet) > 0 {
					children[s.Alias] = append(children[s.Alias], s.SelectionSet)
				}
			case *ast.InlineFragment:
				collect(s.SelectionSet)
			}
		}
	}
	for _, set := range sets {
		collect(set)
	}

	var pairs int
	for key, n := range counts {
		pairs = saturatingAdd(pairs, n*(n-1)/2)
		if merged := children[key]; len(merged) > 0 {
			pairs = saturatingAdd(pairs, mergedFieldPairs(merged))
		}
	}
	return pairs
}

// complexityLimit ignores complexity functions set in graph.Config.
type complexityLimit struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationContextMutator
} = complexityLimit{}

func (complexityLimit) ExtensionName() string { return "ComplexityLimit" }

func (complexityLimit) Validate(graphql.ExecutableSchema) error { return nil }

func (complexityLimit) MutateOperationContext(_ context.Context, opCtx *graphql.OperationContext) *gqlerror.Error {
	price := complexityWalker{fragments: map[string]int{}}.selectionSet(opCtx.Operation.SelectionSet)
	if price > maxGraphqlComplexity {
		err := gqlerror.Errorf("operation has complexity %d, which exceeds the limit of %d", price, maxGraphqlComplexity)
		errcode.Set(err, gqlCodeComplexityLimit)
		return err
	}

	if copies := fieldCopies([]ast.SelectionSet{opCtx.Operation.SelectionSet}); copies > maxGraphqlFieldCopies {
		err := gqlerror.Errorf("operation resolves one field %d times through aliases, which exceeds the limit of %d",
			copies, maxGraphqlFieldCopies)
		errcode.Set(err, gqlCodeComplexityLimit)
		return err
	}
	return nil
}

func fieldCopies(sets []ast.SelectionSet) int {
	aliases := map[string]map[string]struct{}{}
	children := map[string][]ast.SelectionSet{}
	var collect func(ast.SelectionSet)
	collect = func(set ast.SelectionSet) {
		for _, selection := range set {
			switch s := selection.(type) {
			case *ast.Field:
				if strings.HasPrefix(s.Name, "__") {
					continue
				}
				if aliases[s.Name] == nil {
					aliases[s.Name] = map[string]struct{}{}
				}
				aliases[s.Name][s.Alias] = struct{}{}
				if len(s.SelectionSet) > 0 {
					children[s.Alias] = append(children[s.Alias], s.SelectionSet)
				}
			case *ast.InlineFragment:
				collect(s.SelectionSet)
			case *ast.FragmentSpread:
				collect(s.Definition.SelectionSet)
			}
		}
	}
	for _, set := range sets {
		collect(set)
	}

	copies := 1
	for _, keys := range aliases {
		for key := range keys {
			copies = max(copies, saturatingMul(len(keys), fieldCopies(children[key])))
		}
	}
	return copies
}

type complexityWalker struct {
	fragments map[string]int
}

func (w complexityWalker) selectionSet(selections ast.SelectionSet) int {
	var price int
	for _, selection := range selections {
		switch s := selection.(type) {
		case *ast.Field:
			price = saturatingAdd(price, saturatingAdd(1, w.selectionSet(s.SelectionSet)))
		case *ast.FragmentSpread:
			fragment, priced := w.fragments[s.Name]
			if !priced {
				fragment = w.selectionSet(s.Definition.SelectionSet)
				w.fragments[s.Name] = fragment
			}
			price = saturatingAdd(price, fragment)
		case *ast.InlineFragment:
			price = saturatingAdd(price, w.selectionSet(s.SelectionSet))
		}
	}
	return price
}

type schemaSelectionLimit struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationContextMutator
} = schemaSelectionLimit{}

func (schemaSelectionLimit) ExtensionName() string { return "SchemaSelectionLimit" }

func (schemaSelectionLimit) Validate(graphql.ExecutableSchema) error { return nil }

func (schemaSelectionLimit) MutateOperationContext(_ context.Context, opCtx *graphql.OperationContext) *gqlerror.Error {
	keys := map[string]struct{}{}
	collectSchemaKeys(opCtx.Operation.SelectionSet, keys, map[string]bool{})
	if len(keys) <= 1 {
		return nil
	}

	err := gqlerror.Errorf("an operation may select __schema only once")
	errcode.Set(err, errcode.ValidationFailed)
	return err
}

func collectSchemaKeys(set ast.SelectionSet, keys map[string]struct{}, spread map[string]bool) {
	for _, selection := range set {
		switch s := selection.(type) {
		case *ast.Field:
			if s.Name == "__schema" {
				keys[s.Alias] = struct{}{}
			}
		case *ast.InlineFragment:
			collectSchemaKeys(s.SelectionSet, keys, spread)
		case *ast.FragmentSpread:
			if !spread[s.Name] {
				spread[s.Name] = true
				collectSchemaKeys(s.Definition.SelectionSet, keys, spread)
			}
		}
	}
}

func saturatingAdd(a, b int) int {
	if b > math.MaxInt-a {
		return math.MaxInt
	}
	return a + b
}

func saturatingMul(a, b int) int {
	if a != 0 && b > math.MaxInt/a {
		return math.MaxInt
	}
	return a * b
}
