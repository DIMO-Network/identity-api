package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/DIMO-Network/identity-api/graph/model"
	"github.com/DIMO-Network/identity-api/internal/apierr"
	"github.com/DIMO-Network/identity-api/internal/repositories"
	"github.com/DIMO-Network/identity-api/internal/repositories/base"
	"github.com/DIMO-Network/identity-api/internal/repositories/vehicle"
	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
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
// as main does, over the given resolver. Every request runs in ctx.
func errorPolicyEntryPoints(ctx context.Context, r *Resolver) map[string]entryPoint {
	es := NewExecutableSchema(Config{Resolvers: r})

	srv := handler.New(es)
	srv.AddTransport(transport.POST{})
	ApplyErrorPolicy(srv)

	mcpExec := NewMCPExecutor(es)

	return map[string]entryPoint{
		"http": func(t *testing.T, query string) []byte {
			body, err := json.Marshal(map[string]string{"query": query})
			require.NoError(t, err)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/query", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			return rec.Body.Bytes()
		},
		"mcp": func(t *testing.T, query string) []byte {
			out, err := mcpExec.Execute(ctx, query, nil)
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

	mocked := errorPolicyEntryPoints(context.Background(), &Resolver{vehicle: mockVehicle})
	real := errorPolicyEntryPoints(context.Background(), &Resolver{vehicle: realVehicle})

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

			// gqlgen's own wrappers (graphql.ErrorOnPath, gqlerror.Wrap) turn a
			// raw error into an uncoded *gqlerror.Error whose message is the
			// raw text. server-garage v0.6.0 passed those through verbatim.
			t.Run("raw error via ErrorOnPath in a list resolver is masked", func(t *testing.T) {
				mockVehicle.EXPECT().GetVehicles(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, _ *int, _ *string, _ *int, _ *string, _ *model.VehiclesFilter) (*model.VehicleConnection, error) {
						return nil, graphql.ErrorOnPath(ctx, fmt.Errorf("failed to count vehicles: %w", errSecretDB))
					})

				raw := mocked[name](t, `{vehicles(first: 10) {totalCount}}`)
				var resp gqlResponse
				require.NoError(t, json.Unmarshal(raw, &resp), string(raw))
				require.Len(t, resp.Errors, 1, string(raw))
				assert.Equal(t, errorhandler.InternalErrorMessage, resp.Errors[0].Message)
				assert.Equal(t, errorhandler.CodeInternalServerError, resp.Errors[0].Extensions["code"])
				assert.Equal(t, []any{"vehicles"}, resp.Errors[0].Path)
				for _, secret := range []string{"identity-db", "password", "pq:", "SELECT", "identity_api", "failed to count"} {
					assert.NotContains(t, string(raw), secret)
				}
			})

			t.Run("uncoded gqlerror.Wrap in a list of errors is masked", func(t *testing.T) {
				mockVehicle.EXPECT().GetVehicles(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, gqlerror.List{gqlerror.Wrap(errSecretDB)})

				raw := mocked[name](t, `{vehicles(first: 10) {totalCount}}`)
				msg, code := decodeOneError(t, raw)
				assert.Equal(t, errorhandler.InternalErrorMessage, msg)
				assert.Equal(t, errorhandler.CodeInternalServerError, code)
				for _, secret := range []string{"identity-db", "password", "pq:", "SELECT", "identity_api"} {
					assert.NotContains(t, string(raw), secret)
				}
			})

			t.Run("ErrorOnPath around a not-found error is still NOT_FOUND", func(t *testing.T) {
				mockVehicle.EXPECT().GetVehicles(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, _ *int, _ *string, _ *int, _ *string, _ *model.VehiclesFilter) (*model.VehicleConnection, error) {
						return nil, graphql.ErrorOnPath(ctx, apierr.NotFoundError{Msg: "no vehicles for owner"})
					})

				msg, code := decodeOneError(t, mocked[name](t, `{vehicles(first: 10) {totalCount}}`))
				assert.Equal(t, "no vehicles for owner", msg)
				assert.Equal(t, errorhandler.CodeNotFound, code)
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

			// gqlgen reports scalar unmarshal errors outside the field
			// interceptors, so MaskRawErrors never sees them: they must be
			// coded where the scalar is unmarshalled. No resolver runs, so
			// the mock expects no calls.
			for _, tc := range []struct {
				name     string
				query    string
				wantMsg  string
				wantPath []any
			}{
				{
					name:     "invalid Address in an input field",
					query:    `{vehicles(first: 10, filterBy: {owner: "0x123"}) {totalCount}}`,
					wantMsg:  "owner: not a valid hex address",
					wantPath: []any{"vehicles", "filterBy", "owner"},
				},
				{
					name:     "Address that is not a string",
					query:    `{vehicles(first: 10, filterBy: {owner: 5}) {totalCount}}`,
					wantMsg:  "owner: expected a string",
					wantPath: []any{"vehicles", "filterBy", "owner"},
				},
				{
					name:     "invalid Address argument",
					query:    `{rewards(user: "nope") {totalTokens}}`,
					wantMsg:  "user: not a valid hex address",
					wantPath: []any{"rewards", "user"},
				},
				{
					name:     "invalid BigInt",
					query:    `{connection(by: {tokenId: "12x"}) {name}}`,
					wantMsg:  "tokenId: not a valid decimal integer",
					wantPath: []any{"connection", "by", "tokenId"},
				},
				{
					name:     "invalid Bytes",
					query:    `{dcn(by: {node: "0xabc"}) {name}}`,
					wantMsg:  "node: not valid hex bytes: hex string of odd length",
					wantPath: []any{"dcn", "by", "node"},
				},
			} {
				t.Run(tc.name+" is a coded input error", func(t *testing.T) {
					raw := mocked[name](t, tc.query)
					var resp gqlResponse
					require.NoError(t, json.Unmarshal(raw, &resp), string(raw))
					require.Len(t, resp.Errors, 1, string(raw))
					assert.Equal(t, tc.wantMsg, resp.Errors[0].Message)
					assert.Equal(t, errorhandler.CodeBadUserInput, resp.Errors[0].Extensions["code"])
					assert.Equal(t, tc.wantPath, resp.Errors[0].Path)
					assert.NotContains(t, string(raw), errorhandler.InternalErrorMessage)
					assert.NotContains(t, string(raw), errorhandler.CodeInternalServerError)
				})
			}
		})
	}
}

// logLine is one line errorPresenter wrote.
type logLine struct {
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// TestErrorPolicyLogLevels checks that caller mistakes are logged below error
// level and server failures at error level, on both entry points.
func TestErrorPolicyLogLevels(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"http", "mcp"} {
		for _, tc := range []struct {
			name      string
			setup     func(*MockVehicleRepository)
			query     string
			wantLevel string
			wantCode  string
			httpOnly  bool // MCP returns parse and validation errors as a Go error, unpresented
		}{
			{
				name: "not found is debug",
				setup: func(m *MockVehicleRepository) {
					m.EXPECT().GetVehicle(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, repositories.ErrNotFound)
				},
				query:     `{vehicle(tokenId: 5) {tokenId}}`,
				wantLevel: "debug",
				wantCode:  errorhandler.CodeNotFound,
			},
			{
				name:      "bad input is warn",
				query:     `{node(id: "garbage") {id}}`,
				wantLevel: "warn",
				wantCode:  errorhandler.CodeBadUserInput,
			},
			{
				name:      "bad scalar argument is warn",
				query:     `{vehicles(first: 1, filterBy: {owner: "0xnope"}) {totalCount}}`,
				wantLevel: "warn",
				wantCode:  errorhandler.CodeBadUserInput,
			},
			{
				name:      "validation failure is debug",
				query:     `{vehicle(tokenId: 5) {noSuchField}}`,
				wantLevel: "debug",
				wantCode:  errorhandler.CodeGraphQLValidationFailed,
				httpOnly:  true,
			},
			{
				name: "client hang-up is warn",
				setup: func(m *MockVehicleRepository) {
					m.EXPECT().GetVehicle(gomock.Any(), gomock.Any(), gomock.Any()).
						Return(nil, fmt.Errorf("query vehicle: %w", context.Canceled))
				},
				query:     `{vehicle(tokenId: 5) {tokenId}}`,
				wantLevel: "warn",
				wantCode:  errorhandler.CodeInternalServerError,
			},
			{
				name: "raw repository error is error",
				setup: func(m *MockVehicleRepository) {
					m.EXPECT().GetVehicle(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, errSecretDB)
				},
				query:     `{vehicle(tokenId: 5) {tokenId}}`,
				wantLevel: "error",
				wantCode:  errorhandler.CodeInternalServerError,
			},
		} {
			if tc.httpOnly && name != "http" {
				continue
			}
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				mockVehicle := NewMockVehicleRepository(gomock.NewController(t))
				if tc.setup != nil {
					tc.setup(mockVehicle)
				}
				var buf bytes.Buffer
				logger := zerolog.New(&buf).Level(zerolog.DebugLevel)

				eps := errorPolicyEntryPoints(logger.WithContext(context.Background()), &Resolver{vehicle: mockVehicle})
				_, code := decodeOneError(t, eps[name](t, tc.query))
				assert.Equal(t, tc.wantCode, code)

				lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
				require.Len(t, lines, 1, buf.String())
				var line logLine
				require.NoError(t, json.Unmarshal([]byte(lines[0]), &line), lines[0])
				assert.Equal(t, tc.wantLevel, line.Level, lines[0])
				assert.Equal(t, tc.wantCode, line.Code, lines[0])
			})
		}
	}
}

func TestErrorPresenterUncodedIsError(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := zerolog.New(&buf)
	gqlErr := errorPresenter(logger.WithContext(context.Background()), errSecretDB)

	assert.Equal(t, "internal server error", gqlErr.Message)
	var line logLine
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line), buf.String())
	assert.Equal(t, "error", line.Level)
}
