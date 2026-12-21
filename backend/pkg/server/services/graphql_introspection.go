package services

import (
	"context"
	"slices"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

const maxGraphqlIntrospectionLists = 2

var introspectionListFields = []string{"fields", "interfaces", "possibleTypes", "inputFields"}

type introspectionDepthLimit struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationContextMutator
} = introspectionDepthLimit{}

func (introspectionDepthLimit) ExtensionName() string { return "IntrospectionDepthLimit" }

func (introspectionDepthLimit) Validate(graphql.ExecutableSchema) error { return nil }

func (introspectionDepthLimit) MutateOperationContext(_ context.Context, opCtx *graphql.OperationContext) *gqlerror.Error {
	lists := introspectionWalker{fragments: map[introspectionFragment]int{}}.lists(opCtx.Operation.SelectionSet, false)
	if lists <= maxGraphqlIntrospectionLists {
		return nil
	}

	err := gqlerror.Errorf("operation nests %d introspection lists, which exceeds the limit of %d",
		lists, maxGraphqlIntrospectionLists)
	errcode.Set(err, gqlCodeComplexityLimit)
	return err
}

type introspectionFragment struct {
	name  string
	below bool
}

type introspectionWalker struct {
	fragments map[introspectionFragment]int
}

func (w introspectionWalker) lists(selections ast.SelectionSet, below bool) int {
	var deepest int
	for _, selection := range selections {
		switch s := selection.(type) {
		case *ast.Field:
			lists := w.lists(s.SelectionSet, below || s.Name == "__schema" || s.Name == "__type")
			if below && slices.Contains(introspectionListFields, s.Name) {
				lists++
			}
			deepest = max(deepest, lists)
		case *ast.FragmentSpread:
			fragment := introspectionFragment{name: s.Name, below: below}
			lists, walked := w.fragments[fragment]
			if !walked {
				lists = w.lists(s.Definition.SelectionSet, below)
				w.fragments[fragment] = lists
			}
			deepest = max(deepest, lists)
		case *ast.InlineFragment:
			deepest = max(deepest, w.lists(s.SelectionSet, below))
		}
	}
	return deepest
}
