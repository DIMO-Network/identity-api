package base

import (
	"context"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
)

func resolverCtx(selections ...*ast.Field) context.Context {
	set := make(ast.SelectionSet, len(selections))
	for i, f := range selections {
		set[i] = f
	}
	ctx := graphql.WithOperationContext(context.Background(), &graphql.OperationContext{})
	return graphql.WithFieldContext(ctx, &graphql.FieldContext{
		Field: graphql.CollectedField{Field: &ast.Field{Name: "vehicles"}, Selections: set},
	})
}

func TestTotalCountRequested(t *testing.T) {
	nodes := &ast.Field{Name: "nodes", Alias: "nodes"}

	require.True(t, TotalCountRequested(context.Background()), "outside a resolver")
	require.False(t, TotalCountRequested(resolverCtx(nodes)), "not selected")
	require.True(t, TotalCountRequested(resolverCtx(nodes, &ast.Field{Name: "totalCount", Alias: "totalCount"})), "selected")
	require.True(t, TotalCountRequested(resolverCtx(&ast.Field{Name: "totalCount", Alias: "n"})), "selected under an alias")
}
