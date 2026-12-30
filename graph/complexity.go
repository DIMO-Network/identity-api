package graph

import (
	"context"
	"math"
	"strings"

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

// queryCost is charged for each database query a top-level field makes: one
// for the field, and one more for a connection's COUNT. At the default limit
// of 250,000 an operation can hold about a dozen top-level connections.
const queryCost = 10_000

// nestedQueryCost is charged for each query a nested connection makes per
// parent row: its page and its COUNT. It is smaller than queryCost so a full
// page of vehicles with a nested connection under each stays well under the
// default limit.
const nestedQueryCost = 100

// perRowQueryFields are the nested fields, other than connections, whose
// resolvers make a backend call once per parent row: a database query not
// batched by a loader, or a lookup that a loader deduplicates but still makes
// once per distinct row (Vehicle.definition calls fetch-api per vehicle).
// Keyed by "Type.field".
var perRowQueryFields = map[string]bool{
	"Vehicle.earnings":           true,
	"Vehicle.sacd":               true,
	"Vehicle.definition":         true,
	"AftermarketDevice.earnings": true,
}

// connectionEntityType is a schema type whose name ends in Connection but
// which is a vehicle connection entity, not a page of results.
const connectionEntityType = "Connection"

// queryTypeName is the schema's root query type.
const queryTypeName = "Query"

// ComplexityLimit rejects operations whose cost exceeds Max. Max 0 only
// measures: the cost is recorded and large operations are logged.
//
// The cost of a field is 1 plus the cost of its selections, and a paginated
// field (one that takes first or last) multiplies its selections by the page
// size requested, or by the maximum page size when none is given. Nested
// connections therefore cost what they can fetch: vehicles(first: 100) with
// sacds(first: 100) under it is 10,000 rows, not two fields.
//
// Each top-level field also runs a database query of its own, and a
// connection runs a COUNT over the same filter as well. Most connections do
// so whether or not totalCount is selected, so the cost does not depend on it. A top-level field adds queryCost per query. A
// nested connection runs its query and COUNT once per parent row, so it adds
// nestedQueryCost per query inside its parent's page multiplier. Other nested
// fields are served by batching loaders, except the few in perRowQueryFields,
// which make a backend call once per row and add nestedQueryCost.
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
	w := costWalker{vars: vars, fragments: map[string]int{}, budget: maxVisits}
	return w.selectionCost(op.SelectionSet, 0)
}

// maxDepth stops the walk on fragment cycles; validation rejects those, but
// the walk must not depend on it.
const maxDepth = 64

// maxVisits bounds the work of one walk. Fragment costs are memoized, so a
// valid document visits each selection once; this is a backstop.
const maxVisits = 100_000

// costWalker computes costs for one operation. A fragment's cost does not
// depend on where it is spread (page multipliers apply outside it), so each
// fragment is costed once: fragments that spread each other many times over
// cannot make the walk exponential.
type costWalker struct {
	vars      map[string]any
	fragments map[string]int
	budget    int
}

func (w *costWalker) selectionCost(set ast.SelectionSet, depth int) int {
	if depth > maxDepth {
		return maxComplexity
	}
	total := 0
	for _, sel := range set {
		w.budget--
		if w.budget < 0 {
			return maxComplexity
		}
		var cost int
		switch s := sel.(type) {
		case *ast.Field:
			cost = w.fieldCost(s, depth)
		case *ast.InlineFragment:
			cost = w.selectionCost(s.SelectionSet, depth+1)
		case *ast.FragmentSpread:
			cost = w.fragmentCost(s, depth)
		}
		total = satAdd(total, cost)
		if total == maxComplexity {
			return total
		}
	}
	return total
}

func (w *costWalker) fragmentCost(s *ast.FragmentSpread, depth int) int {
	if s.Definition == nil {
		return 0
	}
	if cost, ok := w.fragments[s.Name]; ok {
		return cost
	}
	cost := w.selectionCost(s.Definition.SelectionSet, depth+1)
	w.fragments[s.Name] = cost
	return cost
}

func (w *costWalker) fieldCost(f *ast.Field, depth int) int {
	children := w.selectionCost(f.SelectionSet, depth+1)
	cost := satAdd(1, satMul(children, pageSize(f, w.vars)))
	connection := isConnection(f)
	switch {
	case isRootField(f) && connection:
		cost = satAdd(cost, 2*queryCost)
	case isRootField(f):
		cost = satAdd(cost, queryCost)
	case connection:
		cost = satAdd(cost, 2*nestedQueryCost)
	case isPerRowQuery(f):
		cost = satAdd(cost, nestedQueryCost)
	}
	return cost
}

// isConnection reports whether f returns a page of results: it takes first or
// last, or its type is a *Connection page type.
func isConnection(f *ast.Field) bool {
	if f.Definition == nil {
		return false
	}
	if takesPageArgs(f) {
		return true
	}
	name := f.Definition.Type.Name()
	return strings.HasSuffix(name, "Connection") && name != connectionEntityType
}

func takesPageArgs(f *ast.Field) bool {
	return f.Definition.Arguments.ForName("first") != nil || f.Definition.Arguments.ForName("last") != nil
}

// isPerRowQuery reports whether f is one of perRowQueryFields.
func isPerRowQuery(f *ast.Field) bool {
	return f.ObjectDefinition != nil && perRowQueryFields[f.ObjectDefinition.Name+"."+f.Name]
}

// isRootField reports whether f is a field of the root query type, other
// than an introspection field such as __typename or __schema.
func isRootField(f *ast.Field) bool {
	return f.ObjectDefinition != nil && f.ObjectDefinition.Name == queryTypeName && !strings.HasPrefix(f.Name, "__")
}

// pageSize is how many items a paginated field can return: its first or last
// argument, capped at the maximum page size, or the maximum when neither is
// set. A connection with no page arguments, which returns everything, counts
// the maximum. Other fields count once.
func pageSize(f *ast.Field, vars map[string]any) int {
	if f.Definition == nil {
		return 1
	}
	if !takesPageArgs(f) {
		if isConnection(f) {
			return base.MaxPageSize
		}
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
