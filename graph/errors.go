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
	"github.com/rs/zerolog"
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
// rest (Node, for one). It is built with apierr, like every other coded error
// here, so it carries no "reason" extension.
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
	t.SetErrorPresenter(errorPresenter)
}

// errorPresenter is errorhandler.ErrorPresenter with log levels that match
// who is at fault. Caller mistakes (a token id that does not exist, a bad
// argument, a query that does not validate) are routine and logged below
// error level; only internal server errors and uncoded errors, which
// MaskRawErrors should have coded, stay at error. What the caller receives
// is the same either way.
func errorPresenter(ctx context.Context, err error) *gqlerror.Error {
	gqlErr, ok := errors.AsType[*gqlerror.Error](err)
	if !ok {
		return errorhandler.ErrorPresenter(ctx, err)
	}
	level := presentLogLevel(gqlErr)
	if level == zerolog.ErrorLevel {
		return errorhandler.ErrorPresenter(ctx, err)
	}
	zerolog.Ctx(ctx).WithLevel(level).
		Err(gqlErr.Err).
		Str("gqlPath", gqlErr.Path.String()).
		Fields(gqlErr.Extensions).
		Msg(gqlErr.Message)
	return gqlErr
}

// presentLogLevel is the level errorPresenter logs gqlErr at.
func presentLogLevel(gqlErr *gqlerror.Error) zerolog.Level {
	switch errorhandler.ErrCode(gqlErr) {
	case errorhandler.CodeNotFound,
		errorhandler.CodeGraphQLParseFailed,
		errorhandler.CodeGraphQLValidationFailed:
		return zerolog.DebugLevel
	case errorhandler.CodeBadUserInput,
		errorhandler.CodeBadRequest,
		errorhandler.CodeUnauthorized,
		errorhandler.CodeForbidden,
		errorhandler.CodeTooManyRequests:
		return zerolog.WarnLevel
	}
	// A client that hangs up mid-query fails whatever was running; the mask
	// codes that INTERNAL_SERVER_ERROR, but nothing is wrong with the server.
	if errors.Is(gqlErr, context.Canceled) {
		return zerolog.WarnLevel
	}
	return zerolog.ErrorLevel
}

// NewMCPExecutor is the executor behind /mcp. It runs operations on the schema
// directly, not through the HTTP server, so it needs the same error policy or
// MCP clients would get raw resolver errors verbatim.
func NewMCPExecutor(es graphql.ExecutableSchema, exts ...graphql.HandlerExtension) mcpserver.GraphQLExecutor {
	return mcpserver.NewGQLGenExecutor(es, func(e *executor.Executor) {
		for _, ext := range exts {
			e.Use(ext)
		}
		ApplyErrorPolicy(e)
		ApplyQueryLimits(e)
	})
}
