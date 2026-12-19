package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/lexer"
)

// limitEntryPoints builds the HTTP server and the MCP executor the way main
// does: the shared limits and error policy, no resolvers behind them.
func limitEntryPoints(t *testing.T) (http.Handler, map[string]entryPoint) {
	t.Helper()
	es := NewExecutableSchema(Config{Resolvers: &Resolver{}})

	srv := handler.New(es)
	srv.AddTransport(transport.POST{})
	ApplyQueryLimits(srv)
	ApplyErrorPolicy(srv)
	limited := LimitBodyBytes(srv)

	mcpExec := NewMCPExecutor(es)
	ctx := context.Background()

	return limited, map[string]entryPoint{
		"http": func(t *testing.T, query string) []byte {
			t.Helper()
			body, err := json.Marshal(map[string]string{"query": query})
			require.NoError(t, err)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/query", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			limited.ServeHTTP(rec, req)
			return rec.Body.Bytes()
		},
		"mcp": func(t *testing.T, query string) []byte {
			t.Helper()
			out, err := mcpExec.Execute(ctx, query, nil)
			if err != nil {
				// Parse and validation failures come back as one joined error.
				return []byte(err.Error())
			}
			return out
		},
	}
}

func TestQueryLimits_TokenLimit(t *testing.T) {
	_, eps := limitEntryPoints(t)
	query := "{" + strings.Repeat("__typename ", maxQueryTokens) + "}"

	for name, run := range eps {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, string(run(t, query)), "exceeded token limit")
		})
	}
}

func TestQueryLimits_ValidationErrorCap(t *testing.T) {
	_, eps := limitEntryPoints(t)

	// 600 fields under one alias, alternating between two different fields:
	// every pair conflicts, so uncapped validation reports ~n^2/4 errors.
	var sb strings.Builder
	sb.WriteString("{ vehicle(tokenId: 1) {")
	sb.WriteString(strings.Repeat(" a:tokenId a:owner", 300))
	sb.WriteString(" } }")

	for name, run := range eps {
		t.Run(name, func(t *testing.T) {
			raw := run(t, sb.String())
			require.Less(t, len(raw), 16<<10)
			summary := fmt.Sprintf("too many validation errors; only the first %d are reported", maxValidationErrors)
			if name == "mcp" {
				require.Contains(t, string(raw), summary)
				require.Equal(t, maxValidationErrors, strings.Count(string(raw), "conflict because"))
				return
			}

			var resp gqlResponse
			require.NoError(t, json.Unmarshal(raw, &resp), string(raw))
			require.Len(t, resp.Errors, maxValidationErrors+1, string(raw))
			require.Equal(t, summary, resp.Errors[maxValidationErrors].Message)
		})
	}
}

func TestQueryLimits_ValidationErrorCapIsTotal(t *testing.T) {
	_, eps := limitEntryPoints(t)

	// Unknown fields trip one rule, unused variables another; 15 of each is
	// 30 errors, so the total (not each rule) must be cut at 20 plus summary.
	var vars, fields strings.Builder
	for i := range 15 {
		fmt.Fprintf(&vars, "$v%d: Int ", i)
		fmt.Fprintf(&fields, "nope%d ", i)
	}
	q := fmt.Sprintf("query(%s) { vehicle(tokenId: 1) { %s} }", vars.String(), fields.String())

	var resp gqlResponse
	require.NoError(t, json.Unmarshal(eps["http"](t, q), &resp))
	require.Len(t, resp.Errors, maxValidationErrors+1)
	require.Contains(t, resp.Errors[maxValidationErrors].Message, "too many validation errors")

	// The budget is per validation, not shared across requests.
	require.NoError(t, json.Unmarshal(eps["http"](t, q), &resp))
	require.Len(t, resp.Errors, maxValidationErrors+1)
}

func post(h http.Handler, body string, chunked bool) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/query", strings.NewReader(body))
	if chunked {
		req.ContentLength = -1
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestQueryLimits_BodyCap(t *testing.T) {
	limited, _ := limitEntryPoints(t)

	const prefix = `{"query":"{ __typename }","pad":"`
	pad := func(total int) string {
		return prefix + strings.Repeat("x", total-len(prefix)-2) + `"}`
	}

	for _, chunked := range []bool{false, true} {
		over := pad(maxGraphQLBodyBytes + 1)
		require.Len(t, over, maxGraphQLBodyBytes+1)
		require.Equal(t, http.StatusRequestEntityTooLarge, post(limited, over, chunked).Code, "chunked=%v", chunked)

		exact := pad(maxGraphQLBodyBytes)
		require.Len(t, exact, maxGraphQLBodyBytes)
		rec := post(limited, exact, chunked)
		require.Equal(t, http.StatusOK, rec.Code, "chunked=%v", chunked)
		require.Contains(t, rec.Body.String(), "__typename", "chunked=%v", chunked)
	}
}

func lexTokens(t *testing.T, q string) int {
	t.Helper()
	lex := lexer.New(&ast.Source{Input: q})
	n := 0
	for {
		tok, err := lex.ReadToken()
		require.NoError(t, err)
		if tok.Kind == lexer.EOF {
			return n
		}
		n++
	}
}

// TestQueryLimits_RealQueryPasses checks every MCP tool query, and the largest
// legitimate hand-written shape (many aliased page selections), against the
// token limit and the schema, without running resolvers.
func TestQueryLimits_RealQueryPasses(t *testing.T) {
	schema := NewExecutableSchema(Config{Resolvers: &Resolver{}}).Schema()

	queries := map[string]string{}
	for _, tool := range MCPTools {
		queries[tool.Name] = tool.Query
	}
	var sb strings.Builder
	sb.WriteString("{")
	for i := range 100 {
		fmt.Fprintf(&sb, " v%d: vehicles(first: 10) { nodes { tokenId owner mintedAt definition { make model year } } }", i)
	}
	sb.WriteString(" }")
	queries["aliased-pages"] = sb.String()

	largest := 0
	for name, q := range queries {
		largest = max(largest, lexTokens(t, q))
		_, errs := gqlparser.LoadQueryWithRules(schema, q, cappedValidationRules())
		require.Empty(t, errs, name)
	}
	require.Less(t, largest, maxQueryTokens)
	t.Logf("largest real query: %d tokens (limit %d)", largest, maxQueryTokens)

	// And the limit itself lets such a query through on both entry points.
	_, eps := limitEntryPoints(t)
	for ep, run := range eps {
		require.NotContains(t, string(run(t, `{ __typename }`)), "exceeded token limit", ep)
	}
}
