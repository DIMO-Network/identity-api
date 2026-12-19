package graph

import (
	"net/http"

	"github.com/99designs/gqlgen/graphql/executor"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/vektah/gqlparser/v2/validator/core"
	"github.com/vektah/gqlparser/v2/validator/rules"
)

const (
	// maxQueryTokens bounds the parser, and with it validation, which runs
	// before the complexity check. The largest legitimate query is far below it.
	maxQueryTokens = 3000
	// maxValidationErrors bounds the validation errors one request can
	// produce. Alternating aliased fields yield about n^2/4 of them from a
	// small body, which is how a few KiB became hundreds of MiB of response.
	maxValidationErrors = 20
	// maxGraphQLBodyBytes bounds a /query or /mcp request body.
	maxGraphQLBodyBytes = 1 << 20
)

// cappedValidationRules is the default rule set with each rule's error
// reporting capped per call: the first maxValidationErrors are reported, then
// one summary error. Dropped errors never build their messages. Rules run on
// one goroutine per validation, so the counter is a plain int.
func cappedValidationRules() *rules.Rules {
	capped := rules.NewRules()
	for name, fn := range rules.NewDefaultRules().GetInner() {
		capped.AddRule(name, func(ev *core.Events, add core.AddErrFunc) {
			n := 0
			fn(ev, func(opts ...core.ErrorOption) {
				n++
				switch {
				case n <= maxValidationErrors:
					add(opts...)
				case n == maxValidationErrors+1:
					add(core.Message("too many validation errors; only the first %d are reported", maxValidationErrors))
				}
			})
		})
	}
	return capped
}

// QueryLimitsTarget is satisfied by the HTTP GraphQL server and the MCP
// executor's *executor.Executor.
type QueryLimitsTarget interface {
	SetParserTokenLimit(int)
}

// ApplyQueryLimits installs the parser token limit and the validation error
// cap on every GraphQL entry point (HTTP and MCP). Do not combine it with
// SetDisableSuggestion: gqlgen would then re-add its own, uncapped rules.
func ApplyQueryLimits(t QueryLimitsTarget) {
	t.SetParserTokenLimit(maxQueryTokens)
	switch v := t.(type) {
	case *handler.Server:
		v.SetValidationRulesFn(cappedValidationRules)
	case *executor.Executor:
		v.SetDefaultRulesFn(cappedValidationRules)
	}
}

// LimitBodyBytes refuses requests whose body exceeds maxGraphQLBodyBytes with
// 413: at once when Content-Length says so, otherwise as the body is read.
func LimitBodyBytes(next http.Handler) http.Handler {
	limited := http.MaxBytesHandler(next, maxGraphQLBodyBytes)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxGraphQLBodyBytes {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		limited.ServeHTTP(w, r)
	})
}
