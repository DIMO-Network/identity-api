package graph

import (
	"context"
	"errors"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/executor"
	"github.com/DIMO-Network/identity-api/internal/apierr"
	"github.com/DIMO-Network/identity-api/internal/repositories"
	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/DIMO-Network/server-garage/pkg/mcpserver"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// ErrorPolicyTarget is what both the HTTP GraphQL server and the MCP executor
// expose for extensions and error presentation.
type ErrorPolicyTarget interface {
	Use(graphql.HandlerExtension)
	SetErrorPresenter(graphql.ErrorPresenterFunc)
}

// maskRawErrors keeps raw resolver errors (SQL and driver text, database
// hosts, definitions catalog URLs and settings) away from callers: they reach
// the client as a coded "internal server error" and stay whole in the log.
// Coded gqlerrors (see package apierr) pass unchanged, and so do the
// repositories' not-found errors, coded NOT_FOUND.
var maskRawErrors = errorhandler.MaskRawErrors{PassThrough: []errorhandler.PassThroughFunc{
	passThroughNotFound,
}}

// passThroughNotFound codes apierr.NotFoundError and repositories.ErrNotFound
// as NOT_FOUND, built fresh on every use. Resolvers that know what was looked
// up turn ErrNotFound into a more specific message first; this covers the
// rest (Node, for one). The errorhandler constructors are not used because
// they mark every code with reason "Internal Server Error".
func passThroughNotFound(_ context.Context, err error) (*gqlerror.Error, bool) {
	var coded *gqlerror.Error
	var nf apierr.NotFoundError
	switch {
	case errors.As(err, &nf):
		coded = apierr.NotFound(nf.Msg)
	case errors.Is(err, repositories.ErrNotFound):
		coded = apierr.NotFound(repositories.ErrNotFound.Error())
	default:
		return nil, false
	}
	coded.Err = err // for the log
	return coded, true
}

// ApplyErrorPolicy installs the error masking and logging every GraphQL entry
// point (HTTP and MCP) must share.
func ApplyErrorPolicy(t ErrorPolicyTarget) {
	t.Use(maskRawErrors)
	t.SetErrorPresenter(errorhandler.ErrorPresenter)
}

// NewMCPExecutor is the executor behind /mcp. It runs operations on the schema
// directly, not through the HTTP server, so it needs the same error policy or
// MCP clients would get raw resolver errors verbatim.
func NewMCPExecutor(es graphql.ExecutableSchema) mcpserver.GraphQLExecutor {
	return mcpserver.NewGQLGenExecutor(es, func(e *executor.Executor) { ApplyErrorPolicy(e) })
}
