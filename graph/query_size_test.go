package graph

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/99designs/gqlgen/graphql/introspection"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

// sizeRunners runs a query on /query and on the MCP executor.
func sizeRunners(t *testing.T) map[string]func(string) string {
	t.Helper()
	_, eps := limitEntryPoints(t)
	runners := map[string]func(string) string{}
	for name, run := range eps {
		runners[name] = func(q string) string { return string(run(t, q)) }
	}
	return runners
}

func sizeError(t *testing.T, query string) error {
	t.Helper()
	doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: query}, maxQueryTokens)
	require.NoError(t, err)
	if gqlErr := checkQuerySize(doc); gqlErr != nil {
		return gqlErr
	}
	return nil
}

func TestQuerySize_Refused(t *testing.T) {
	const (
		tooMany   = "query selects too many fields; the limit is"
		tooLong   = "query is too long"
		tooSchema = "query selects too much of the schema at once"
		tooNested = "query puts too many fields inside nested fragments"
		tooOften  = "query selects the same fields too many times"
		longName  = "query has a name of 101 characters"
	)
	long := strings.Repeat("a", maxNameLength+1)
	inline := func(levels int, content string) string {
		return strings.Repeat("... { ", levels) + content + strings.Repeat(" }", levels)
	}

	list := `["` + strings.Repeat("a", 9000) + `"]`

	// 60 fragments that each use the next one twice.
	var doubling strings.Builder
	doubling.WriteString("{ __schema { types { ...f0 } } }")
	for i := range 60 {
		fmt.Fprintf(&doubling, " fragment f%d on __Type { ...f%d ...f%d }", i, i+1, i+1)
	}
	doubling.WriteString(" fragment f60 on __Type { name }")

	refused := map[string]struct{ query, want string }{
		"doubling fragments": {doubling.String(), tooMany},
		"too many fields":    {"{" + aliases(55, `__type(name: "Query") { ...f }`) + " } fragment f on __Type {" + aliases(400, "name") + " }", tooMany},

		"schema fields":              {"{ __schema { types {" + aliases(720, "name") + " } } }", tooSchema},
		"schema descriptions":        {"{ __schema { types {" + aliases(160, "description") + " } } }", tooSchema},
		"schema fields in fragments": {"{ __schema { types { ...a ...a ...a ...a } } } fragment a on __Type {" + aliases(180, "name") + " }", tooSchema},
		"schema fields, long names":  {"{ __schema { types {" + strings.ReplaceAll(aliases(140, "name"), " a", " "+strings.Repeat("a", 97)) + " } } }", tooSchema},

		"nested inline fragments": {"{ __schema { " + inline(60, "queryType { name }") + " } }", tooNested},
		"nesting with fields":     {"{ __schema { queryType { " + inline(7, "ofType { "+inline(7, "name")+" }") + " } } }", tooNested},
		"second of one name":      {"{ __typename } fragment f on Query { __typename } fragment f on Query { " + inline(60, "__typename") + " }", tooNested},

		"repeated":                  {"{" + strings.Repeat(" __typename", 400) + " }", tooOften},
		"repeated across fragments": {"{ ...a ...b } fragment a on Query {" + strings.Repeat(" __typename", 200) + " } fragment b on Query {" + strings.Repeat(" __typename", 200) + " }", tooOften},
		"repeated in repeated":      {"{ __schema {" + strings.Repeat(" queryType {"+strings.Repeat(" name", 20)+" }", 20) + " } }", tooOften},
		"repeated fragment":         {"{" + strings.Repeat(" ...f", 40) + " } fragment f on Query {" + strings.Repeat(" __typename", 10) + " }", tooOften},

		"long field":    {"{ " + long + " }", longName},
		"long alias":    {"{ " + long + ": __typename }", longName},
		"long argument": {"{ __type(" + long + ": 1) { name } }", longName},
		"long fragment": {"{ ..." + long + " } fragment " + long + " on Query { __typename }", longName},

		"long value per operation":     {operations(120, "__type(name: "+list+") { name }"), tooLong},
		"long directive per operation": {operations(120, "__typename @include(if: "+list+")"), tooLong},
		"long value per fragment":      {"{ ...a0 } " + spreadBy(120, "__type(name: "+list+") { name }"), tooLong},
		"nested lists":                 {"{ __type(name: " + strings.Repeat("[", 200) + `"` + strings.Repeat("a", 9000) + `"` + strings.Repeat("]", 200) + ") { name } }", tooLong},
		"nested objects":               {"{ __type(name: " + strings.Repeat("{a: ", 200) + `"` + strings.Repeat("a", 9000) + `"` + strings.Repeat("}", 200) + ") { name } }", tooLong},
	}
	for entry, run := range sizeRunners(t) {
		for name, tc := range refused {
			t.Run(entry+"/"+name, func(t *testing.T) {
				require.Contains(t, run(tc.query), tc.want)
			})
		}
	}

	// Validation words this the same, so ask the check itself.
	require.ErrorContains(t, sizeError(t, "{ ...a } fragment a on Query { ...b } fragment b on Query { ...a ...b }"), "within itself")
}

// operations is n operations that select the same fields through a fragment.
func operations(n int, fields string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "query q%d { ...f } ", i)
	}
	return b.String() + "fragment f on Query { " + fields + " }"
}

// spreadBy is n fragments that each select the same fields through another.
func spreadBy(n int, fields string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "fragment a%d on Query { ...f } ", i)
	}
	return b.String() + "fragment f on Query { " + fields + " }"
}

func aliases(n int, field string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, " a%d: %s", i, field)
	}
	return b.String()
}

func TestQuerySize_Allowed(t *testing.T) {
	srv := handler.New(NewExecutableSchema(Config{Resolvers: &Resolver{}}))
	srv.AddTransport(transport.POST{})
	srv.Use(extension.Introspection{})
	ApplyQueryLimits(srv)
	http := func(q string) string {
		body, err := json.Marshal(map[string]string{"query": q})
		require.NoError(t, err)
		return post(srv, string(body), false).Body.String()
	}
	// A page made of components, each with a fragment inside its parent's.
	components := "{ __schema { queryType { ...c0 } } }"
	for i := range 8 {
		components += fmt.Sprintf(" fragment c%d on __Type { name kind description ...c%d }", i, i+1)
	}
	components += " fragment c8 on __Type { name kind }"

	allowed := map[string]string{
		"introspection":   introspection.Query,
		"components":      components,
		"repeated 100x":   "{ __schema { queryType {" + strings.Repeat(" name kind", 100) + " } } }",
		"shared fragment": "{ __schema { queryType {" + strings.Repeat(" ...f", 100) + " } } } fragment f on __Type { name kind }",
		"aliases":         "{" + aliases(15, `__type(name: "Query") { name kind fields { name } }`) + " }",
		"longest name":    "{ " + strings.Repeat("a", maxNameLength) + ": __typename }",
		"long string":     `{ __type(name: "` + strings.Repeat("a", 100_000) + `") { name } __typename }`,
	}
	for name, query := range allowed {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, sizeError(t, query))
			require.Contains(t, http(query), `"data":{"`)
		})
	}
}

// Clients ask for many vehicles or licenses in one query by aliasing. Whatever
// fits maxQueryTokens without fragments passes, and so does a fragment on each.
func TestQuerySize_BatchesPass(t *testing.T) {
	var b strings.Builder
	b.WriteString("{")
	for i := range 230 {
		fmt.Fprintf(&b, " v%d: vehicle(tokenId: %d) { owner }", i, i)
	}
	b.WriteString(" }")
	require.NoError(t, sizeError(t, b.String()))

	b.Reset()
	b.WriteString("{")
	for i := range 200 {
		fmt.Fprintf(&b, " v%d: vehicle(tokenId: %d) { ...f }", i, i)
	}
	b.WriteString(" } fragment f on Vehicle { id tokenId tokenDID owner mintedAt name image definition { id make model year } syntheticDevice { tokenId } aftermarketDevice { tokenId serial } }")
	require.NoError(t, sizeError(t, b.String()))

	// 200 nodes with 50 fields each.
	require.NoError(t, sizeError(t, "{"+aliases(200, `node(id: "V_kQE") { ...f }`)+" } fragment f on Vehicle {"+aliases(50, "owner")+" }"))
}

func TestQuerySize_NoLimitWithoutFragments(t *testing.T) {
	// Every selection is at least one token.
	require.Greater(t, maxQuerySelections, maxQueryTokens)
	require.Greater(t, maxPlaceCopies, maxQueryTokens)
}
