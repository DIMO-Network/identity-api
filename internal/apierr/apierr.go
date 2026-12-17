// Package apierr builds the GraphQL errors identity-api means its callers to
// see. Every error a resolver returns that is not one of these (or another
// *gqlerror.Error) is masked by errorhandler.MaskRawErrors to a coded
// "internal server error", so caller mistakes must be coded here, at the
// source, with a message that is safe to show.
package apierr

import (
	"fmt"

	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// New returns a caller-facing error with the given message and code. gqlgen
// fills in the path when the resolver returns it.
func New(code, msg string) *gqlerror.Error {
	return &gqlerror.Error{
		Message:    msg,
		Extensions: map[string]any{"code": code},
	}
}

// BadInput reports an invalid argument, coded BAD_USER_INPUT. msg reaches the
// caller verbatim, so it must not carry raw error text.
func BadInput(msg string) *gqlerror.Error {
	return New(errorhandler.CodeBadUserInput, msg)
}

// BadInputf is BadInput with a format string.
func BadInputf(format string, args ...any) *gqlerror.Error {
	return BadInput(fmt.Sprintf(format, args...))
}

// NotFound reports a missing object, coded NOT_FOUND.
func NotFound(msg string) *gqlerror.Error {
	return New(errorhandler.CodeNotFound, msg)
}

// NotFoundf is NotFound with a format string.
func NotFoundf(format string, args ...any) *gqlerror.Error {
	return NotFound(fmt.Sprintf(format, args...))
}

// Internal hides err behind a coded "internal server error". err stays in the
// gqlerror's Err, which errorhandler.ErrorPresenter logs. Use it where a raw
// error would otherwise be wrapped into a gqlerror (and so pass the masker).
func Internal(err error) *gqlerror.Error {
	return &gqlerror.Error{
		Err:        err,
		Message:    errorhandler.InternalErrorMessage,
		Extensions: map[string]any{"code": errorhandler.CodeInternalServerError},
	}
}

// NotFoundError is a plain-error form of NotFound, for errors that are
// shared or cached (a dataloader result, say). gqlgen sets the path on the
// *gqlerror.Error a resolver returns, so one gqlerror must not be returned
// from two fields; MaskRawErrors builds a fresh NOT_FOUND gqlerror from this
// on every use instead (graph registers the pass-through).
type NotFoundError struct {
	Msg string
}

// Error implements error.
func (e NotFoundError) Error() string { return e.Msg }
