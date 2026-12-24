package graph

import (
	"context"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
)

// Validating and running a query can cost far more than its length suggests.
// These limits bound that cost, far above what DIMO's own clients send.
const (
	// maxQuerySelections bounds the fields a document selects with its fragments
	// expanded. A query without fragments can't reach it: maxQueryTokens stops
	// it first.
	maxQuerySelections = 20_000
	// maxQueryText bounds the bytes of names, values and directives in a
	// document with its fragments expanded: validation compares and quotes them.
	// A value inside a list or an object counts again for each level.
	maxQueryText = 1_000_000
	// maxIntrospectionText bounds what one operation selects under __schema and
	// __type, in the bytes it returns, roughly, for each type or field listed.
	// The complexity limit doesn't know how long those lists are. The standard
	// introspection query, with every option on, needs about 6,500.
	maxIntrospectionText = 16_000
	// maxRepeatedPairs bounds the selections that share a response name in one
	// place, counted in pairs: validation compares each pair. 100 identical
	// fields are 4,950 pairs, plus as many for each field they select.
	maxRepeatedPairs = 50_000
	// maxPlaceCopies bounds the selections in one place, where each fragment
	// around a field counts it, and what it selects, double: gqlgen before
	// v0.17.92 gathers that many copies.
	maxPlaceCopies = 5000
	// maxNameLength bounds every name, aliases included: they are repeated in
	// results and errors.
	maxNameLength = 100
)

// querySizeLimit refuses a query over one of the limits above, before it is
// validated.
type querySizeLimit struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationParameterMutator
} = querySizeLimit{}

// ExtensionName implements graphql.HandlerExtension.
func (querySizeLimit) ExtensionName() string { return "QuerySizeLimit" }

// Validate implements graphql.HandlerExtension.
func (querySizeLimit) Validate(graphql.ExecutableSchema) error { return nil }

// MutateOperationParameters changes nothing; it only checks the query.
func (querySizeLimit) MutateOperationParameters(_ context.Context, params *graphql.RawParams) *gqlerror.Error {
	src := &ast.Source{Input: params.Query}
	doc, err := parser.ParseQueryWithTokenLimit(src, maxQueryTokens)
	if err != nil {
		return nil //nolint:nilerr // The executor parses it again and reports the error.
	}
	gqlErr := checkNameLengths(src)
	if gqlErr == nil {
		gqlErr = checkQuerySize(doc)
	}
	if gqlErr != nil {
		errcode.Set(gqlErr, errcode.ValidationFailed)
	}
	return gqlErr
}

// checkNameLengths checks every name in a document that parses.
func checkNameLengths(src *ast.Source) *gqlerror.Error {
	lex := lexer.New(src)
	for {
		tok, err := lex.ReadToken()
		if err != nil || tok.Kind == lexer.EOF {
			return nil //nolint:nilerr // It parsed, so there is no error.
		}
		if tok.Kind == lexer.Name && len(tok.Value) > maxNameLength {
			return gqlerror.Errorf("query has a name of %d characters; the limit is %d", len(tok.Value), maxNameLength)
		}
	}
}

func checkQuerySize(doc *ast.QueryDocument) *gqlerror.Error {
	s := querySizer{fragments: doc.Fragments, sizes: make(map[string]querySize, len(doc.Fragments))}
	var total querySize
	introspection := 0
	for _, op := range doc.Operations {
		size := s.selections(op.SelectionSet)
		introspection = max(introspection, size.introspection)
		size = size.withText(directivesText(op.Directives))
		for _, v := range op.VariableDefinitions {
			size = size.withText(len(v.Variable) + len(v.Type.Name()) + valueText(v.DefaultValue) + directivesText(v.Directives))
		}
		total = total.with(size)
	}
	// Fragments are validated on their own too: unused ones, and each one of
	// those that share a name.
	for _, f := range doc.Fragments {
		total = total.with(s.definition(f))
	}
	switch {
	case s.cycle != "":
		return gqlerror.Errorf("Cannot spread fragment %q within itself.", s.cycle)
	case total.selections > maxQuerySelections:
		return gqlerror.Errorf("query selects too many fields; the limit is %d, counting a fragment each time it is used", maxQuerySelections)
	case total.text > maxQueryText:
		return gqlerror.Errorf("query is too long, counting a fragment each time it is used; pass long values as variables")
	case introspection > maxIntrospectionText:
		return gqlerror.Errorf("query selects too much of the schema at once")
	}

	// Only now, because this expands the fragments.
	for _, op := range doc.Operations {
		if err := s.checkPlace([]weightedSet{{op.SelectionSet, 1}}); err != nil {
			return err
		}
	}
	for _, f := range doc.Fragments {
		if err := s.checkPlace([]weightedSet{{f.SelectionSet, 1}}); err != nil {
			return err
		}
	}
	return nil
}

// querySize is the size of a part of a query with its fragments expanded. The
// counts stop just above their limits.
type querySize struct {
	selections    int
	text          int // bytes of names, values and directives
	result        int // roughly the bytes these selections return for one object
	introspection int // result, for what is under __schema and __type
}

// with adds a part next to this one.
func (q querySize) with(part querySize) querySize {
	return querySize{
		min(q.selections+part.selections, maxQuerySelections+1),
		min(q.text+part.text, maxQueryText+1),
		min(q.result+part.result, maxIntrospectionText+1),
		min(q.introspection+part.introspection, maxIntrospectionText+1),
	}
}

// withText adds text to this one.
func (q querySize) withText(n int) querySize {
	return q.with(querySize{text: n})
}

// fieldResult is roughly how many bytes a field of the schema comes back as,
// next to its name.
func fieldResult(name string) int {
	if name == "description" {
		return 100
	}
	return 20
}

func directivesText(directives ast.DirectiveList) int {
	n := 0
	for _, d := range directives {
		n += len(d.Name) + argumentsText(d.Arguments)
	}
	return n
}

func argumentsText(arguments ast.ArgumentList) int {
	n := 0
	for _, a := range arguments {
		n += len(a.Name) + valueText(a.Value)
	}
	return n
}

// valueText is the text of a value and of each value inside it, which an error
// can quote on its own.
func valueText(v *ast.Value) int {
	_, all := valueTexts(v)
	return all
}

func valueTexts(v *ast.Value) (own, all int) {
	if v == nil {
		return 0, 0
	}
	own = len(v.Raw) + 1
	for _, c := range v.Children {
		childOwn, childAll := valueTexts(c.Value)
		own += len(c.Name) + childOwn
		all += childAll
	}
	return own, own + all
}

// querySizer measures a document. Each fragment is measured once and its size
// reused, so that measuring takes time in step with the document's length.
type querySizer struct {
	fragments ast.FragmentDefinitionList
	sizes     map[string]querySize
	cycle     string
	pairs     int
}

// measuring marks a fragment whose size is being worked out.
var measuring = querySize{selections: -1}

func (s *querySizer) selections(set ast.SelectionSet) querySize {
	var size querySize
	for _, sel := range set {
		part := querySize{selections: 1}
		switch sel := sel.(type) {
		case *ast.Field:
			part.text = len(sel.Alias) + len(sel.Name) + argumentsText(sel.Arguments) + directivesText(sel.Directives)
			part.result = len(sel.Alias) + fieldResult(sel.Name)
			part = part.with(s.selections(sel.SelectionSet))
			if sel.Name == "__schema" || sel.Name == "__type" {
				part.introspection = part.result
			}
		case *ast.InlineFragment:
			part.text = len(sel.TypeCondition) + directivesText(sel.Directives)
			part = part.with(s.selections(sel.SelectionSet))
		case *ast.FragmentSpread:
			part.text = len(sel.Name) + directivesText(sel.Directives)
			part = part.with(s.fragment(sel.Name))
		}
		size = size.with(part)
	}
	return size
}

func (s *querySizer) fragment(name string) querySize {
	if size, ok := s.sizes[name]; ok {
		if size == measuring {
			s.cycle = name
			return querySize{}
		}
		return size
	}
	def := s.fragments.ForName(name)
	if def == nil {
		return querySize{} // Validation reports it.
	}
	s.sizes[name] = measuring
	size := s.definition(def)
	s.sizes[name] = size
	return size
}

func (s *querySizer) definition(f *ast.FragmentDefinition) querySize {
	return s.selections(f.SelectionSet).withText(len(f.Name) + len(f.TypeCondition) + directivesText(f.Directives))
}

// weightedSet is a selection set and how often it counts for maxPlaceCopies.
type weightedSet struct {
	set    ast.SelectionSet
	copies int
}

// place is one place in a query: everything selected for one object, by an
// operation or by fields that share a response name.
type place struct {
	repeats map[string]int           // selections by response name
	inner   map[string][]weightedSet // what they select in turn
	order   []string                 // the keys of inner
	copies  int                      // capped at maxPlaceCopies+1
}

// checkPlace checks one place, then the places inside it.
func (s *querySizer) checkPlace(sets []weightedSet) *gqlerror.Error {
	p := place{repeats: map[string]int{}, inner: map[string][]weightedSet{}}
	for _, set := range sets {
		s.collect(set, &p)
	}
	if p.copies > maxPlaceCopies {
		return gqlerror.Errorf("query puts too many fields inside nested fragments")
	}
	if s.pairs > maxRepeatedPairs {
		return gqlerror.Errorf("query selects the same fields too many times")
	}
	for _, name := range p.order {
		if err := s.checkPlace(p.inner[name]); err != nil {
			return err
		}
	}
	return nil
}

// collect adds a selection set to a place, through the fragments in it.
func (s *querySizer) collect(from weightedSet, p *place) {
	inFragment := min(2*from.copies, maxPlaceCopies+1)
	for _, sel := range from.set {
		switch sel := sel.(type) {
		case *ast.Field:
			name := sel.Alias // the field's name when it has no alias
			s.pairs = min(s.pairs+p.repeats[name], maxRepeatedPairs+1)
			p.repeats[name]++
			p.copies = min(p.copies+from.copies, maxPlaceCopies+1)
			if len(sel.SelectionSet) > 0 {
				if p.inner[name] == nil {
					p.order = append(p.order, name)
				}
				p.inner[name] = append(p.inner[name], weightedSet{sel.SelectionSet, from.copies})
			}
		case *ast.InlineFragment:
			s.collect(weightedSet{sel.SelectionSet, inFragment}, p)
		case *ast.FragmentSpread:
			if def := s.fragments.ForName(sel.Name); def != nil {
				s.collect(weightedSet{def.SelectionSet, inFragment}, p)
			}
		}
	}
}
