package query

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/baseveo/baseveo-go/suggest"
)

// maximumRelationships bounds the subqueries one request can generate (decision 0017).
const maximumRelationships = 10

// relationship links a parent table to an embedded one, resolved from a foreign key.
type relationship struct {
	target Table
	// toOne relations give an object or null; the others an array.
	toOne bool
	// For a direct relationship, targetColumns of the target equal parentColumns of the parent.
	targetColumns []string
	parentColumns []string
	// For a many-to-many relationship, the junction table and its two foreign keys.
	junction         *Table
	junctionToParent ForeignKey
	junctionToTarget ForeignKey
	// names are what a hint may name to choose this relationship; label is how errors name it.
	names []string
	label string
}

// level is one select list once its relations are resolved: its columns, its relations, and
// the parameters (filters, order, limit, offset) that apply to its rows.
type level struct {
	table      Table
	items      []selectItem
	parameters url.Values
	embeds     []embed
}

// embed is a relation of a level, with its own level inside.
type embed struct {
	item     selectItem
	relation relationship
	// path prefixes the names of its parameters in errors, such as "comments.".
	path  string
	inner level
}

// embedParameters are the parameters of a relation besides its filters.
var embedParameters = []string{"order", "limit", "offset"}

// planner resolves the relations of a select list, looking tables up in the catalog.
type planner struct {
	related func(name string) (Table, error)
	count   int
}

// plan resolves items over table and splits parameters between the table and its relations:
// a parameter named after a relation's output name and a dot goes to that relation.
func (planner *planner) plan(table Table, items []selectItem, parameters url.Values, path string) (level, error) {
	current := level{table: table, items: items, parameters: url.Values{}}
	nested := map[string]url.Values{}
	for _, item := range items {
		if !item.embedded {
			continue
		}
		planner.count++
		if planner.count > maximumRelationships {
			return level{}, &Error{
				Reason: ReasonTooManyRelationships, Parameter: "select", Position: item.position,
				Message: fmt.Sprintf("a request may embed at most %d relationships", maximumRelationships),
			}
		}
		nested[item.outputName()] = url.Values{}
	}
	for name, values := range parameters {
		prefix, rest, found := strings.Cut(name, ".")
		if target, isRelation := nested[prefix]; found && isRelation {
			target[rest] = values
			continue
		}
		current.parameters[name] = values
	}
	for _, item := range items {
		if !item.embedded {
			continue
		}
		relation, err := planner.resolve(table, item)
		if err != nil {
			return level{}, err
		}
		childPath := path + item.outputName() + "."
		inner, err := planner.plan(relation.target, item.children, nested[item.outputName()], childPath)
		if err != nil {
			return level{}, err
		}
		current.embeds = append(current.embeds, embed{item: item, relation: relation, path: childPath, inner: inner})
	}
	return current, nil
}

// resolve finds the one relationship between parent and the table an item names.
func (planner *planner) resolve(parent Table, item selectItem) (relationship, error) {
	if planner.related == nil {
		return relationship{}, errors.New("relationships need a catalog to look tables up")
	}
	var candidates []relationship
	related := map[string]bool{}
	for _, key := range parent.ForeignKeys {
		related[key.Table], related[key.ReferencedTable] = true, true
		if key.Table == parent.Name && key.ReferencedTable == item.name {
			candidates = append(candidates, relationship{
				toOne: true, targetColumns: key.ReferencedColumns, parentColumns: key.Columns,
				names: append([]string{key.Name}, key.Columns...), label: item.name + "!" + key.Name,
			})
		}
		if key.ReferencedTable == parent.Name && key.Table == item.name {
			candidates = append(candidates, relationship{
				targetColumns: key.Columns, parentColumns: key.ReferencedColumns,
				names: append([]string{key.Name}, key.Columns...), label: item.name + "!" + key.Name,
			})
		}
		if key.ReferencedTable == parent.Name && key.Table != item.name && key.Table != parent.Name {
			junctions, err := planner.throughJunction(key, item.name)
			if err != nil {
				return relationship{}, err
			}
			candidates = append(candidates, junctions...)
		}
	}
	if item.hint != "" {
		candidates = slices.DeleteFunc(candidates, func(candidate relationship) bool { return !slices.Contains(candidate.names, item.hint) })
	}
	switch len(candidates) {
	case 0:
		message := fmt.Sprintf("no relationship between %s and %s: relationships come from foreign keys", parent.Name, item.name)
		if item.hint != "" {
			message = fmt.Sprintf("no relationship between %s and %s through %s", parent.Name, item.name, item.hint)
		}
		delete(related, parent.Name)
		return relationship{}, &Error{
			Reason: ReasonUnknownRelationship, Parameter: "select", Position: item.position, Message: message,
			Suggestion: suggest.Closest(item.name, slices.Sorted(mapKeys(related))),
		}
	case 1:
	default:
		labels := make([]string, len(candidates))
		for index, candidate := range candidates {
			labels[index] = candidate.label
		}
		slices.Sort(labels)
		return relationship{}, &Error{
			Reason: ReasonAmbiguousRelationship, Parameter: "select", Position: item.position, Expected: labels,
			Message: fmt.Sprintf("%s and %s are related in more than one way: name the foreign key, for example %s", parent.Name, item.name, labels[0]),
		}
	}

	chosen := candidates[0]
	target, err := planner.related(item.name)
	if err != nil {
		return relationship{}, err
	}
	chosen.target = target
	// A one-to-many relationship whose foreign key is unique in the target is one-to-one.
	if chosen.junction == nil && !chosen.toOne && hasUniqueKeyWithin(target, chosen.targetColumns) {
		chosen.toOne = true
	}
	return chosen, nil
}

// throughJunction finds many-to-many relationships through the table holding toParent: one of
// its other foreign keys must reference target, and both keys must lie within one of its
// unique keys, so that each pair appears once.
func (planner *planner) throughJunction(toParent ForeignKey, target string) ([]relationship, error) {
	junction, err := planner.related(toParent.Table)
	if err != nil {
		return nil, err
	}
	var found []relationship
	for _, toTarget := range junction.ForeignKeys {
		if toTarget.Table != junction.Name || toTarget.ReferencedTable != target || toTarget.Name == toParent.Name {
			continue
		}
		if !hasUniqueKeyCovering(junction, append(slices.Clone(toParent.Columns), toTarget.Columns...)) {
			continue
		}
		found = append(found, relationship{
			junction: &junction, junctionToParent: toParent, junctionToTarget: toTarget,
			names: []string{junction.Name, toParent.Name, toTarget.Name}, label: target + "!" + junction.Name,
		})
	}
	return found, nil
}

// hasUniqueKeyWithin reports whether a unique key of table uses only columns.
func hasUniqueKeyWithin(table Table, columns []string) bool {
	return slices.ContainsFunc(table.UniqueKeys, func(key []string) bool {
		return !slices.ContainsFunc(key, func(column string) bool { return !slices.Contains(columns, column) })
	})
}

// hasUniqueKeyCovering reports whether a unique key of table contains every one of columns.
func hasUniqueKeyCovering(table Table, columns []string) bool {
	return slices.ContainsFunc(table.UniqueKeys, func(key []string) bool {
		return !slices.ContainsFunc(columns, func(column string) bool { return !slices.Contains(key, column) })
	})
}

func mapKeys(set map[string]bool) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for key := range set {
			if !yield(key) {
				return
			}
		}
	}
}

// selectExpressions writes the select list of a level: its columns, then a subquery per relation.
func (statement *builder) selectExpressions(current level, qualifier, reference string) (string, error) {
	expressions, err := columnsOf(current.table, qualifier, current.items)
	if err != nil {
		return "", err
	}
	for _, relation := range current.embeds {
		subquery, err := statement.embedded(relation, reference)
		if err != nil {
			return "", err
		}
		expressions = append(expressions, subquery+" AS "+quoteIdentifier(relation.item.outputName()))
	}
	return strings.Join(expressions, ", "), nil
}

// nextAlias gives the FROM alias of a new relation subquery: "e1", "e2"…
func (statement *builder) nextAlias() (string, string) {
	statement.aliases++
	number := strconv.Itoa(statement.aliases)
	return quoteIdentifier("e" + number), quoteIdentifier("j" + number)
}

// embedded writes the subquery of a relation, correlated to its parent through reference.
func (statement *builder) embedded(relation embed, parentReference string) (string, error) {
	alias, junctionAlias := statement.nextAlias()
	source, err := statement.embeddedSource(relation, parentReference, alias, junctionAlias)
	if err != nil {
		return "", err
	}
	columns, err := statement.selectExpressions(relation.inner, alias, alias)
	if err != nil {
		return "", err
	}
	row := quoteIdentifier(strings.Trim(alias, `"`) + "_row")
	if relation.relation.toOne {
		return fmt.Sprintf("(SELECT row_to_json(%s) FROM (SELECT %s%s) AS %s)", row, columns, source, row), nil
	}
	order, err := orderBy(relation.relation.target, alias, relation.inner.parameters.Get("order"))
	if err != nil {
		return "", prefixed(err, relation.path)
	}
	paging, err := statement.embeddedPaging(relation)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("(SELECT coalesce(json_agg(%s), '[]'::json) FROM (SELECT %s%s%s%s) AS %s)", row, columns, source, order, paging, row), nil
}

// embeddedPaging writes the LIMIT and OFFSET of an array relation, if it has them.
func (statement *builder) embeddedPaging(relation embed) (string, error) {
	var paging string
	if relation.inner.parameters.Has("limit") {
		limit, err := nonNegativeInteger(relation.inner.parameters, "limit", 0)
		if err != nil {
			return "", prefixed(err, relation.path)
		}
		paging += " LIMIT " + statement.bind(limit)
	}
	offset, err := nonNegativeInteger(relation.inner.parameters, "offset", 0)
	if err != nil {
		return "", prefixed(err, relation.path)
	}
	if offset > 0 {
		paging += " OFFSET " + statement.bind(offset)
	}
	return paging, nil
}

// embeddedSource writes the FROM and WHERE of a relation: the join to its parent, its own
// filters, and the inner relations it requires.
func (statement *builder) embeddedSource(relation embed, parentReference, alias, junctionAlias string) (string, error) {
	link := relation.relation
	from := " FROM " + link.target.identifier() + " AS " + alias
	var correlation string
	if link.junction != nil {
		from += " JOIN " + link.junction.identifier() + " AS " + junctionAlias + " ON " +
			pairs(junctionAlias, link.junctionToTarget.Columns, alias, link.junctionToTarget.ReferencedColumns)
		correlation = pairs(junctionAlias, link.junctionToParent.Columns, parentReference, link.junctionToParent.ReferencedColumns)
	} else {
		correlation = pairs(alias, link.targetColumns, parentReference, link.parentColumns)
	}
	conditions, err := statement.levelConditions(relation.inner, alias, embedParameters)
	if err != nil {
		return "", prefixed(err, relation.path)
	}
	return from + " WHERE " + strings.Join(append([]string{correlation}, conditions...), " AND "), nil
}

// levelConditions are the filters of a level, then an EXISTS for each of its inner relations.
func (statement *builder) levelConditions(current level, qualifier string, reserved []string) ([]string, error) {
	if err := rejectUnexpected(current.parameters, reserved, true); err != nil {
		return nil, err
	}
	conditions, err := statement.conditions(current.table, qualifier, current.parameters, reserved)
	if err != nil {
		return nil, err
	}
	reference := qualifier
	if reference == "" {
		reference = current.table.identifier()
	}
	for _, relation := range current.embeds {
		if !relation.item.inner {
			continue
		}
		alias, junctionAlias := statement.nextAlias()
		source, err := statement.embeddedSource(relation, reference, alias, junctionAlias)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, "EXISTS (SELECT 1"+source+")")
	}
	return conditions, nil
}

// pairs writes left.columns[i] = right.others[i], joined with AND.
func pairs(left string, columns []string, right string, others []string) string {
	equalities := make([]string, len(columns))
	for index := range columns {
		equalities[index] = columnReference(left, columns[index]) + " = " + columnReference(right, others[index])
	}
	return strings.Join(equalities, " AND ")
}

// prefixed names a relation's parameter in full, such as "comments.order", in an error about it.
func prefixed(err error, path string) error {
	var queryError *Error
	if !errors.As(err, &queryError) || path == "" || queryError.Parameter == "select" || queryError.Parameter == "" {
		return err
	}
	if strings.HasPrefix(queryError.Parameter, path) {
		return err
	}
	queryError.Parameter = path + queryError.Parameter
	return queryError
}
