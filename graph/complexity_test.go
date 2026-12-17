package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
)

func complexityOf(t *testing.T, query string, vars map[string]any) int {
	t.Helper()
	schema := NewExecutableSchema(Config{Resolvers: &Resolver{}}).Schema()
	doc, errs := gqlparser.LoadQueryWithRules(schema, query, nil) // nil = default validation rules
	require.Empty(t, errs)
	require.Len(t, doc.Operations, 1)
	return OperationComplexity(doc.Operations[0], vars)
}

func TestOperationComplexity(t *testing.T) {
	tests := []struct {
		name  string
		query string
		vars  map[string]any
		want  int
	}{
		{
			name:  "one vehicle",
			query: `{ vehicle(tokenId: 1) { tokenId owner } }`,
			want:  3,
		},
		{
			name:  "a page multiplies its selections",
			query: `{ vehicles(first: 10) { nodes { tokenId owner } } }`,
			// vehicles: 1 + 10 * (nodes: 1 + 2)
			want: 31,
		},
		{
			name:  "page size from a variable",
			query: `query($n: Int) { vehicles(first: $n) { nodes { tokenId } } }`,
			vars:  map[string]any{"n": int64(5)},
			want:  11,
		},
		{
			name:  "last counts like first",
			query: `{ vehicles(last: 4) { nodes { tokenId } } }`,
			want:  9,
		},
		{
			name:  "no page size counts the maximum",
			query: `{ vehicles { nodes { tokenId } } }`,
			want:  201,
		},
		{
			name:  "oversized page counts the maximum",
			query: `{ vehicles(first: 100000) { nodes { tokenId } } }`,
			want:  201,
		},
		{
			name:  "nested pages multiply",
			query: `{ vehicles(first: 100) { nodes { sacds(first: 100) { nodes { grantee } } } } }`,
			// vehicles: 1 + 100 * (nodes: 1 + (sacds: 1 + 100 * (nodes: 1 + 1)))
			want: 1 + 100*(1+(1+100*2)),
		},
		{
			name: "fragments count",
			query: `query { vehicles(first: 2) { nodes { ...V } } }
fragment V on Vehicle { tokenId owner }`,
			want: 7,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, complexityOf(t, tt.query, tt.vars))
		})
	}
}

func TestComplexitySaturates(t *testing.T) {
	assert.Equal(t, maxComplexity, satMul(maxComplexity/2, 3))
	assert.Equal(t, maxComplexity, satAdd(maxComplexity, 1))
	assert.Equal(t, 0, satMul(0, maxComplexity))

}

func TestOperationComplexityFragmentFanOut(t *testing.T) {
	// Each fragment spreads the next one twice: walked naively that is 2^40
	// visits. Memoized, it is one visit per fragment.
	const n = 40
	var b strings.Builder
	b.WriteString("{ vehicle(tokenId: 1) { ...F0 } }\n")
	for i := range n {
		fmt.Fprintf(&b, "fragment F%d on Vehicle { tokenId ...F%d ...F%d }\n", i, i+1, i+1)
	}
	fmt.Fprintf(&b, "fragment F%d on Vehicle { tokenId }\n", n)

	done := make(chan int, 1)
	go func() { done <- complexityOf(t, b.String(), nil) }()
	select {
	case cost := <-done:
		assert.Equal(t, maxComplexity, cost)
	case <-time.After(5 * time.Second):
		t.Fatal("complexity walk did not finish: fragment fan-out is not memoized")
	}
}

func TestComplexityLimitRejects(t *testing.T) {
	es := NewExecutableSchema(Config{Resolvers: &Resolver{}})
	query := `{ vehicles(first: 100) { nodes { sacds(first: 100) { nodes { grantee } } } } }`

	post := func(t *testing.T, limit int) gqlResponse {
		t.Helper()
		srv := handler.New(es)
		srv.AddTransport(transport.POST{})
		srv.Use(ComplexityLimit{Max: limit})
		ApplyErrorPolicy(srv)
		body, err := json.Marshal(map[string]string{"query": query})
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var resp gqlResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp
	}

	resp := post(t, 1000)
	require.Len(t, resp.Errors, 1)
	assert.Equal(t, errorhandler.CodeBadRequest, resp.Errors[0].Extensions["code"])
	assert.Contains(t, resp.Errors[0].Message, "too complex")
	assert.JSONEq(t, "null", string(resp.Data))

	// Under the limit the operation runs; with Max 0 it is only measured. The
	// resolver here has no repositories, so it fails inside, not at the limit.
	for _, limit := range []int{1_000_000, 0} {
		resp = post(t, limit)
		for _, e := range resp.Errors {
			assert.NotContains(t, e.Message, "too complex", "limit %d", limit)
		}
	}
}

func TestComplexityLimitOnMCP(t *testing.T) {
	es := NewExecutableSchema(Config{Resolvers: &Resolver{}})
	exec := NewMCPExecutor(es, ComplexityLimit{Max: 10})
	out, err := exec.Execute(t.Context(), `{ vehicles(first: 100) { nodes { tokenId } } }`, nil)
	if err != nil {
		assert.Contains(t, err.Error(), "too complex")
		return
	}
	assert.Contains(t, string(out), "too complex")
}
