package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/DIMO-Network/identity-api/internal/apierr"
	"github.com/DIMO-Network/identity-api/internal/repositories"
	"github.com/DIMO-Network/identity-api/internal/repositories/base"
	"github.com/DIMO-Network/identity-api/internal/repositories/vehicle"
	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// errSecretDB looks like what a driver says when the database is unhappy:
// a host, a user and SQL. None of it may reach a client.
var errSecretDB = errors.New(`pq: password authentication failed for user "identity" (host=identity-db.internal.example:5432): SELECT * FROM "identity_api"."vehicles"`)

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string         `json:"message"`
		Path       []any          `json:"path"`
		Extensions map[string]any `json:"extensions"`
	} `json:"errors"`
}

// entryPoint runs one GraphQL query and returns the raw response body.
type entryPoint func(t *testing.T, query string) []byte

// errorPolicyEntryPoints builds the HTTP server and the MCP executor exactly
// as main does, over the given resolver.
func errorPolicyEntryPoints(r *Resolver) map[string]entryPoint {
	es := NewExecutableSchema(Config{Resolvers: r})

	srv := handler.New(es)
	srv.AddTransport(transport.POST{})
	ApplyErrorPolicy(srv)

	mcpExec := NewMCPExecutor(es)

	return map[string]entryPoint{
		"http": func(t *testing.T, query string) []byte {
			body, err := json.Marshal(map[string]string{"query": query})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			return rec.Body.Bytes()
		},
		"mcp": func(t *testing.T, query string) []byte {
			out, err := mcpExec.Execute(context.Background(), query, nil)
			require.NoError(t, err)
			return out
		},
	}
}

func decodeOneError(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	var resp gqlResponse
	require.NoError(t, json.Unmarshal(raw, &resp), string(raw))
	require.Len(t, resp.Errors, 1, string(raw))
	code, _ := resp.Errors[0].Extensions["code"].(string)
	return resp.Errors[0].Message, code
}

func TestErrorPolicy(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	mockVehicle := NewMockVehicleRepository(ctrl)
	// The real repository answers argument errors before it touches the
	// database, so it needs none.
	realVehicle := vehicle.New(&base.Repository{})

	mocked := errorPolicyEntryPoints(&Resolver{vehicle: mockVehicle})
	real := errorPolicyEntryPoints(&Resolver{vehicle: realVehicle})

	for _, name := range []string{"http", "mcp"} {
		t.Run(name, func(t *testing.T) {
			t.Run("raw repository error is masked", func(t *testing.T) {
				mockVehicle.EXPECT().GetVehicles(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, fmt.Errorf("failed to count vehicles: %w", errSecretDB))

				raw := mocked[name](t, `{vehicles(first: 10) {totalCount}}`)
				msg, code := decodeOneError(t, raw)
				assert.Equal(t, errorhandler.InternalErrorMessage, msg)
				assert.Equal(t, errorhandler.CodeInternalServerError, code)
				for _, secret := range []string{"identity-db", "password", "pq:", "SELECT", "identity_api"} {
					assert.NotContains(t, string(raw), secret)
				}
			})

			t.Run("invalid first/last is a coded input error", func(t *testing.T) {
				msg, code := decodeOneError(t, real[name](t, `{vehicles(first: 1, last: 1) {totalCount}}`))
				assert.Equal(t, "pass `first` or `last`, but not both", msg)
				assert.Equal(t, errorhandler.CodeBadUserInput, code)

				msg, code = decodeOneError(t, real[name](t, `{vehicles(first: 1000) {totalCount}}`))
				assert.Equal(t, "the value 1000 for `first` exceeds the limit 100", msg)
				assert.Equal(t, errorhandler.CodeBadUserInput, code)
			})

			t.Run("malformed tokenDID is a coded input error", func(t *testing.T) {
				msg, code := decodeOneError(t, real[name](t, `{vehicle(tokenDID: "not-a-did") {tokenId}}`))
				assert.Contains(t, msg, "error decoding tokenDID")
				assert.Equal(t, errorhandler.CodeBadUserInput, code)
			})

			t.Run("not found keeps its message and code", func(t *testing.T) {
				mockVehicle.EXPECT().GetVehicle(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, repositories.ErrNotFound)

				msg, code := decodeOneError(t, mocked[name](t, `{vehicle(tokenId: 5) {tokenId}}`))
				assert.Equal(t, "No vehicle with token id 5.", msg)
				assert.Equal(t, errorhandler.CodeNotFound, code)
			})

			t.Run("repositories.ErrNotFound without a resolver message is NOT_FOUND", func(t *testing.T) {
				id, err := base.EncodeGlobalTokenID(vehicle.TokenPrefix, 7)
				require.NoError(t, err)
				mockVehicle.EXPECT().GetVehicle(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, fmt.Errorf("looking up vehicle 7: %w", repositories.ErrNotFound))

				msg, code := decodeOneError(t, mocked[name](t, `{node(id: "`+id+`") {id}}`))
				assert.Equal(t, "not found", msg)
				assert.Equal(t, errorhandler.CodeNotFound, code)
			})

			t.Run("shared not-found error (dataloader) is NOT_FOUND", func(t *testing.T) {
				mockVehicle.EXPECT().GetVehicle(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, fmt.Errorf("loading: %w", apierr.NotFoundError{Msg: "no vehicle with id 9"}))

				msg, code := decodeOneError(t, mocked[name](t, `{vehicle(tokenId: 9) {tokenId}}`))
				assert.Equal(t, "no vehicle with id 9", msg)
				assert.Equal(t, errorhandler.CodeNotFound, code)
			})

			t.Run("bad global id is a coded input error", func(t *testing.T) {
				msg, code := decodeOneError(t, mocked[name](t, `{node(id: "garbage") {id}}`))
				assert.Equal(t, "could not decode global id", msg)
				assert.Equal(t, errorhandler.CodeBadUserInput, code)
			})
		})
	}
}
