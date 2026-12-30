package base

import (
	"context"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/validator/rules"
)

var totalCountSchema = gqlparser.MustLoadSchema(&ast.Source{Input: `
	type Query { vehicles: Connection! }
	type Connection { totalCount: Int! nodes: [Node!]! }
	type Node { id: ID! }
`})

// resolverContexts parses query and returns the context that the resolver of
// each top-level field would be called with, by response name.
func resolverContexts(t *testing.T, query string, variables map[string]any) map[string]context.Context {
	t.Helper()
	doc, errs := gqlparser.LoadQueryWithRules(totalCountSchema, query, rules.NewDefaultRules())
	require.Empty(t, errs)

	opCtx := &graphql.OperationContext{Doc: doc, Operation: doc.Operations[0], Variables: variables}
	ctx := graphql.WithOperationContext(context.Background(), opCtx)

	out := map[string]context.Context{}
	for _, field := range graphql.CollectFields(opCtx, opCtx.Operation.SelectionSet, []string{"Query"}) {
		out[field.Alias] = graphql.WithFieldContext(ctx, &graphql.FieldContext{Field: field})
	}
	return out
}

func TestTotalCountRequested(t *testing.T) {
	require.True(t, TotalCountRequested(context.Background()), "outside a resolver")

	for _, tc := range []struct {
		name      string
		query     string
		variables map[string]any
		want      map[string]bool
	}{
		{name: "not selected", query: `{ vehicles { nodes { id } } }`, want: map[string]bool{"vehicles": false}},
		{name: "typename only", query: `{ vehicles { __typename } }`, want: map[string]bool{"vehicles": false}},
		{name: "selected", query: `{ vehicles { nodes { id } totalCount } }`, want: map[string]bool{"vehicles": true}},
		{name: "aliased", query: `{ vehicles { n: totalCount } }`, want: map[string]bool{"vehicles": true}},
		{name: "nested named fragments", query: `
			{ vehicles { ...A } }
			fragment A on Connection { nodes { id } ...B }
			fragment B on Connection { totalCount }`, want: map[string]bool{"vehicles": true}},
		{name: "inline fragments", query: `{ vehicles { ... on Connection { ... { totalCount } } } }`, want: map[string]bool{"vehicles": true}},
		{name: "selected in the second of two merged fields", query: `{ vehicles { nodes { id } } vehicles { totalCount } }`, want: map[string]bool{"vehicles": true}},
		{name: "field merged in from a query fragment", query: `
			{ vehicles { nodes { id } } ...Q }
			fragment Q on Query { vehicles { totalCount } }`, want: map[string]bool{"vehicles": true}},
		{name: "aliased fields are independent", query: `{ a: vehicles { totalCount } b: vehicles { nodes { id } } }`, want: map[string]bool{"a": true, "b": false}},
		{name: "include false", query: `{ vehicles { nodes { id } totalCount @include(if: false) } }`, want: map[string]bool{"vehicles": false}},
		{name: "skip true", query: `{ vehicles { nodes { id } totalCount @skip(if: true) } }`, want: map[string]bool{"vehicles": false}},
		{name: "include variable true", query: `query ($c: Boolean!) { vehicles { totalCount @include(if: $c) } }`, variables: map[string]any{"c": true}, want: map[string]bool{"vehicles": true}},
		{name: "include variable false", query: `query ($c: Boolean!) { vehicles { nodes { id } totalCount @include(if: $c) } }`, variables: map[string]any{"c": false}, want: map[string]bool{"vehicles": false}},
		{name: "skipped fragment beside a direct selection", query: `
			{ vehicles { ...A @skip(if: true) totalCount } }
			fragment A on Connection { totalCount }`, want: map[string]bool{"vehicles": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := map[string]bool{}
			for alias, ctx := range resolverContexts(t, tc.query, tc.variables) {
				got[alias] = TotalCountRequested(ctx)
			}
			require.Equal(t, tc.want, got)
		})
	}
}
