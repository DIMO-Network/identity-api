package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DIMO-Network/identity-api/graph"
	"github.com/stretchr/testify/require"
)

func testServer() http.Handler {
	return newDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
}

// identity-api has no subscriptions, so /query must not accept a WebSocket
// upgrade: an open socket would only hold a connection and a goroutine per
// client.
func TestServer_RefusesWebSocketUpgrade(t *testing.T) {
	srv := httptest.NewServer(testServer())
	t.Cleanup(srv.Close)

	for _, proto := range []string{"graphql-transport-ws", "graphql-ws"} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/query", nil)
		require.NoError(t, err)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		req.Header.Set("Sec-WebSocket-Protocol", proto)

		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.NotEqual(t, http.StatusSwitchingProtocols, resp.StatusCode, proto)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, proto)
	}
}

// The schema has no Upload scalar, so multipart bodies are refused rather
// than parsed (multipart parsing can spool parts to disk).
func TestServer_RefusesMultipart(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("operations", `{"query":"{ __typename }"}`))
	require.NoError(t, mw.WriteField("map", `{}`))
	require.NoError(t, mw.Close())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/query", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	testServer().ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// The transports identity-api keeps still work.
func TestServer_KeepsGETAndPOST(t *testing.T) {
	rec := httptest.NewRecorder()
	testServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/query?query={__typename}", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"__typename":"Query"`)

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/query", bytes.NewBufferString(`{"query":"{ __typename }"}`))
	req.Header.Set("Content-Type", "application/json")
	testServer().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"__typename":"Query"`)
}

// newDefaultServer must carry the shared query limits, or /query would parse
// and validate unbounded anonymous queries.
func TestServer_AppliesQueryLimits(t *testing.T) {
	body := `{"query":"{` + strings.Repeat("__typename ", 3000) + `}"}`
	req := httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	testServer().ServeHTTP(rec, req)
	require.Contains(t, rec.Body.String(), "exceeded token limit")
}

// A persisted query is checked when it is used by its hash too: the hash
// request carries no query of its own.
func TestServer_LimitsPersistedQueries(t *testing.T) {
	send := func(srv http.Handler, query, hash string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{
			"query":      query,
			"extensions": map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": hash}},
		})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/query", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	for query, want := range map[string]string{
		"{ __typename }": `"__typename":"Query"`,
		"{ " + strings.Repeat("__typename ", 400) + "}": "the same fields too many times",
	} {
		srv := testServer()
		sum := sha256.Sum256([]byte(query))
		hash := hex.EncodeToString(sum[:])
		require.Contains(t, send(srv, query, hash).Body.String(), want)
		require.Contains(t, send(srv, "", hash).Body.String(), want)
	}
}
