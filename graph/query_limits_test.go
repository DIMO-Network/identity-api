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

func TestQueryLimits_BodyCap(t *testing.T) {
	limited, _ := limitEntryPoints(t)

	big := `{"query":"{ __typename }","pad":"` + strings.Repeat("x", maxGraphQLBodyBytes) + `"}`
	require.Greater(t, len(big), maxGraphQLBodyBytes)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/query", strings.NewReader(big))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	limited.ServeHTTP(rec, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)

	// A chunked body (no Content-Length) is cut off as it is read; gqlgen
	// reports the failed read in a 200 response body.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/query", strings.NewReader(big))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	limited.ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), "request body too large")

	// At the cap exactly, the request is read.
	ok := `{"query":"{ __typename }"}`
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/query", strings.NewReader(ok))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	limited.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
}

// TestQueryLimits_RealQueryPasses runs every MCP tool query, and the largest
// legitimate hand-written shape (many aliased page selections), through the
// token limit on both entry points.
func TestQueryLimits_RealQueryPasses(t *testing.T) {
	_, eps := limitEntryPoints(t)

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

	for name, q := range queries {
		for ep, run := range eps {
			t.Run(name+"/"+ep, func(t *testing.T) {
				require.NotContains(t, string(run(t, q)), "exceeded token limit")
			})
		}
	}
}
