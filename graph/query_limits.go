package graph

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/99designs/gqlgen/graphql"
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

// cappedValidationRules is the default rule set with one error budget shared
// by every rule: the first maxValidationErrors are reported, then one summary
// error. Dropped errors never build their messages. gqlgen calls this func
// once per validation (executor.go: defaultRulesFn() on each uncached parse),
// so the counter is scoped to one validation of one document. Rules run
// sequentially on one goroutine, so a plain int is safe.
func cappedValidationRules() *rules.Rules {
	n := 0
	capped := rules.NewRules()
	for name, fn := range rules.NewDefaultRules().GetInner() {
		capped.AddRule(name, func(ev *core.Events, add core.AddErrFunc) {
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
	Use(graphql.HandlerExtension)
	SetParserTokenLimit(int)
}

// ApplyQueryLimits installs the parser token limit, the query size limits and
// the validation error cap on every GraphQL entry point (HTTP and MCP). Call it
// after AutomaticPersistedQuery is installed: that extension fills in the query
// whose size is checked. Do not combine it with
// SetDisableSuggestion: gqlgen would then re-add its own, uncapped rules.
func ApplyQueryLimits(t QueryLimitsTarget) {
	t.SetParserTokenLimit(maxQueryTokens)
	t.Use(querySizeLimit{})
	switch v := t.(type) {
	case *handler.Server:
		v.SetValidationRulesFn(cappedValidationRules)
	case *executor.Executor:
		v.SetDefaultRulesFn(cappedValidationRules)
	default:
		// A new entry point must not silently skip the error cap.
		panic(fmt.Sprintf("graph.ApplyQueryLimits: unsupported target %T", t))
	}
}

// LimitBodyBytes refuses requests whose body exceeds maxGraphQLBodyBytes with
// 413, whether or not Content-Length is declared. The body is read up to the
// cap (a read error other than the cap is a 400) and replayed to next.
func LimitBodyBytes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxGraphQLBodyBytes {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGraphQLBodyBytes))
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				} else {
					http.Error(w, "could not read request body", http.StatusBadRequest)
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		next.ServeHTTP(w, r)
	})
}
