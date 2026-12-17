package graph

import (
	"context"
	"math"

	"github.com/99designs/gqlgen/graphql"
	"github.com/DIMO-Network/identity-api/internal/repositories/base"
	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/rs/zerolog"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// queryComplexity records the cost of every operation, enforced or not, so
// the limit can be set from what callers actually send.
var queryComplexity = promauto.NewHistogram(prometheus.HistogramOpts{
	Namespace: "identity_api",
	Name:      "query_complexity",
	Help:      "Cost of GraphQL operations as computed by ComplexityLimit.",
	Buckets:   []float64{10, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 25000, 50000, 100000, 1e6},
})

// complexityLogAbove is the cost above which an operation's name and cost are
// logged, so the heaviest callers can be found before the limit is lowered.
const complexityLogAbove = 2500

// maxComplexity caps the computed cost so deep nesting cannot overflow.
const maxComplexity = math.MaxInt32

// ComplexityLimit rejects operations whose cost exceeds Max. Max 0 only
// measures: the cost is recorded and large operations are logged.
//
// The cost of a field is 1 plus the cost of its selections, and a paginated
// field (one that takes first or last) multiplies its selections by the page
// size requested, or by the maximum page size when none is given. Nested
// connections therefore cost what they can fetch: vehicles(first: 100) with
// sacds(first: 100) under it is 10,000 rows, not two fields.
type ComplexityLimit struct {
	Max int
}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationContextMutator
} = ComplexityLimit{}

// ExtensionName implements graphql.HandlerExtension.
func (ComplexityLimit) ExtensionName() string { return "IdentityComplexityLimit" }

// Validate implements graphql.HandlerExtension.
func (ComplexityLimit) Validate(graphql.ExecutableSchema) error { return nil }

// MutateOperationContext implements graphql.OperationContextMutator.
func (c ComplexityLimit) MutateOperationContext(ctx context.Context, oc *graphql.OperationContext) *gqlerror.Error {
	if oc.Operation == nil {
		return nil
	}
	cost := OperationComplexity(oc.Operation, oc.Variables)
	queryComplexity.Observe(float64(cost))

	over := c.Max > 0 && cost > c.Max
	if over || cost > complexityLogAbove {
		zerolog.Ctx(ctx).Info().
			Str("operationName", oc.OperationName).
			Int("complexity", cost).
			Int("limit", c.Max).
			Bool("rejected", over).
			Msg("Large GraphQL operation.")
	}
	if !over {
		return nil
	}
	return &gqlerror.Error{
		Message: "query is too complex: request fewer fields or smaller pages",
		Extensions: map[string]any{
			"code":       errorhandler.CodeBadRequest,
			"complexity": cost,
			"limit":      c.Max,
		},
	}
}

// OperationComplexity is the cost of op under ComplexityLimit's rules.
func OperationComplexity(op *ast.OperationDefinition, vars map[string]any) int {
	return selectionCost(op.SelectionSet, vars, 0)
}

// maxDepth stops the walk on fragment cycles; validation rejects those, but
// the walk must not depend on it.
const maxDepth = 64

func selectionCost(set ast.SelectionSet, vars map[string]any, depth int) int {
	if depth > maxDepth {
		return maxComplexity
	}
	total := 0
	for _, sel := range set {
		var cost int
		switch s := sel.(type) {
		case *ast.Field:
			cost = fieldCost(s, vars, depth)
		case *ast.InlineFragment:
			cost = selectionCost(s.SelectionSet, vars, depth+1)
		case *ast.FragmentSpread:
			if s.Definition != nil {
				cost = selectionCost(s.Definition.SelectionSet, vars, depth+1)
			}
		}
		total = satAdd(total, cost)
	}
	return total
}

func fieldCost(f *ast.Field, vars map[string]any, depth int) int {
	children := selectionCost(f.SelectionSet, vars, depth+1)
	return satAdd(1, satMul(children, pageSize(f, vars)))
}

// pageSize is how many items a paginated field can return: its first or last
// argument, capped at the maximum page size, or the maximum when neither is
// set. Fields without those arguments count once.
func pageSize(f *ast.Field, vars map[string]any) int {
	if f.Definition == nil {
		return 1
	}
	if f.Definition.Arguments.ForName("first") == nil && f.Definition.Arguments.ForName("last") == nil {
		return 1
	}
	args := f.ArgumentMap(vars)
	for _, name := range []string{"first", "last"} {
		if n, ok := intArg(args[name]); ok {
			return min(max(n, 1), base.MaxPageSize)
		}
	}
	return base.MaxPageSize
}

func intArg(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(min(max(n, math.MinInt32), math.MaxInt32)), true
	case float64:
		return int(min(max(n, math.MinInt32), math.MaxInt32)), true
	default:
		return 0, false
	}
}

func satAdd(a, b int) int {
	if a > maxComplexity-b {
		return maxComplexity
	}
	return a + b
}

func satMul(a, b int) int {
	if a != 0 && b > maxComplexity/a {
		return maxComplexity
	}
	return a * b
}
