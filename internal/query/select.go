package query

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// selectItem is one entry of a select list: a column, every column (*), or an embedded
// relation with its own list.
type selectItem struct {
	alias string
	name  string
	// position is the character of select where name starts, counted from 1.
	position int
	// hint names the foreign key, or one of its columns, when two tables are related in
	// several ways.
	hint     string
	inner    bool
	embedded bool
	children []selectItem
}

// outputName is the key of the item in each JSON row.
func (item selectItem) outputName() string {
	if item.alias != "" {
		return item.alias
	}
	return item.name
}

// selectParser reads a select list such as id,author:users!inner(email,profiles(*)).
type selectParser struct {
	text  string
	index int
}

func parseSelect(value string) ([]selectItem, error) {
	parser := &selectParser{text: value}
	items, err := parser.list()
	if err != nil {
		return nil, err
	}
	if parser.index != len(value) {
		return nil, parser.fail("unexpected \")\": no relationship to close", nil)
	}
	return items, nil
}

func (parser *selectParser) fail(message string, expected []string) *Error {
	return &Error{
		Reason: ReasonMalformedSelect, Message: message, Parameter: "select",
		Position: positionAfter(parser.text[:parser.index]), Expected: expected,
	}
}

// list reads items separated by commas, up to a closing parenthesis or the end.
func (parser *selectParser) list() ([]selectItem, error) {
	var items []selectItem
	for {
		item, err := parser.item()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if parser.index == len(parser.text) || parser.text[parser.index] == ')' {
			return items, nil
		}
		if parser.next() != ',' {
			return nil, parser.fail(fmt.Sprintf("unexpected %q in select", parser.next()), []string{",", ")"})
		}
		parser.index++
	}
}

// token reads a name up to the next delimiter, without the spaces around it, and returns it
// with the position where it starts.
func (parser *selectParser) token() (string, int) {
	start := parser.index
	for parser.index < len(parser.text) {
		if strings.HasPrefix(parser.text[parser.index:], "::") {
			// A cast, such as age::int, belongs to the name; a single colon ends an alias.
			parser.index += 2
			continue
		}
		if strings.ContainsRune(",():!", rune(parser.text[parser.index])) {
			break
		}
		parser.index++
	}
	raw := parser.text[start:parser.index]
	name := strings.TrimSpace(raw)
	return name, positionAfter(parser.text[:start+strings.Index(raw, name)])
}

func (parser *selectParser) next() byte {
	if parser.index == len(parser.text) {
		return 0
	}
	return parser.text[parser.index]
}

func (parser *selectParser) item() (selectItem, error) {
	var item selectItem
	item.name, item.position = parser.token()
	if parser.next() == ':' {
		parser.index++
		item.alias = item.name
		item.name, item.position = parser.token()
	}
	if item.name == "" {
		return selectItem{}, parser.fail("select expects column names, or table(columns) for a relationship", nil)
	}
	hintPosition := 0
	for parser.next() == '!' {
		if hintPosition == 0 {
			hintPosition = parser.index
		}
		parser.index++
		modifier, _ := parser.token()
		if modifier == "inner" {
			item.inner = true
		} else {
			item.hint = modifier
		}
	}
	if parser.next() != '(' {
		if hintPosition != 0 {
			parser.index = hintPosition
			return selectItem{}, parser.fail(`"!" only follows a relationship, such as users!inner(email)`, nil)
		}
		return item, nil
	}
	parser.index++
	item.embedded = true
	children, err := parser.list()
	if err != nil {
		return selectItem{}, err
	}
	if parser.next() != ')' {
		return selectItem{}, parser.fail("the column list is not closed", []string{",", ")"})
	}
	parser.index++
	item.children = children
	return item, nil
}

// columnsOf writes the plain columns and every column (*) of a select list as SQL, checking
// each against table.
func columnsOf(table Table, qualifier string, items []selectItem) ([]string, error) {
	var columns []string
	for _, item := range items {
		if item.embedded {
			continue
		}
		if item.name == "*" {
			columns = append(columns, everyColumn(table, qualifier)...)
			continue
		}
		expression, err := selectExpression(table, qualifier, item)
		if err != nil {
			return nil, err
		}
		columns = append(columns, expression)
	}
	return columns, nil
}

// everyColumn writes * for every column of table. When one of them holds exact numbers, it
// lists them all instead, so that those can be written as text.
func everyColumn(table Table, qualifier string) []string {
	if !slices.ContainsFunc(table.Columns, func(column Column) bool { return column.ExactType != "" }) {
		if qualifier == "" {
			return []string{"*"}
		}
		return []string{qualifier + ".*"}
	}
	columns := make([]string, 0, len(table.Columns))
	for _, column := range table.Columns {
		reference := columnReference(qualifier, column.Name)
		if column.ExactType != "" {
			reference = exactAsText(reference, column.ExactType) + " AS " + quoteIdentifier(column.Name)
		}
		columns = append(columns, reference)
	}
	return columns
}

// exactTypes are the types, and their other names, whose values the response writes as JSON
// strings: JavaScript would round them as numbers.
var exactTypes = []string{"numeric", "decimal", "bigint", "int8"}

// exactCastType gives the ExactType of a cast written in select, such as amount::numeric or
// ids::int8[]: empty when the cast leaves a JSON number or another type.
func exactCastType(typeName string) string {
	base, isArray := strings.CutSuffix(strings.ToLower(typeName), "[]")
	if !slices.Contains(exactTypes, base) {
		return ""
	}
	if isArray {
		return base + "[]"
	}
	return base
}

// exactAsText writes expression, of the exact number type exactType, as text: its exact
// decimal digits, which to_json then writes as a string. Arrays become arrays of text, with
// their NULL elements kept.
func exactAsText(expression, exactType string) string {
	if strings.HasSuffix(exactType, "[]") {
		return "CAST(" + expression + " AS text[])"
	}
	return "CAST(" + expression + " AS text)"
}

// castType accepts type names such as int, double precision or text[]: words of letters,
// digits and underscores, so that the name can go into the SQL as it is.
var castType = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*( [A-Za-z_][A-Za-z0-9_]*)*(\[\])?$`)

// selectExpression writes one column of a select list: a column, a JSON path in one, either
// optionally cast (data->>age::int), under its alias or, for a path, its last key.
func selectExpression(table Table, qualifier string, item selectItem) (string, error) {
	name, typeName, cast := strings.Cut(item.name, "::")
	selected, err := resolveTarget(table, qualifier, name, "select")
	if err != nil {
		return "", placeTargetError(err, item.position, "select")
	}
	expression := selected.sql
	if cast {
		if !castType.MatchString(typeName) {
			return "", &Error{
				Reason: ReasonMalformedSelect, Parameter: "select",
				Position: item.position + utf8.RuneCountInString(name) + 2,
				Message:  fmt.Sprintf("%q is not a type name: write column::type, such as age::int or tags::text[]", typeName),
			}
		}
		expression = "CAST(" + expression + " AS " + typeName + ")"
	}
	exactType := selected.exactType
	if cast {
		exactType = exactCastType(typeName)
	}
	if exactType != "" {
		expression = exactAsText(expression, exactType)
	}
	outputName := item.alias
	if outputName == "" && name != selected.last {
		outputName = selected.last
	}
	if outputName == "" && (cast || exactType != "") {
		outputName = name
	}
	if outputName != "" {
		expression += " AS " + quoteIdentifier(outputName)
	}
	return expression, nil
}

// baseColumn is the column an item reads, without its JSON path or cast.
func baseColumn(name string) string {
	name, _, _ = strings.Cut(name, "::")
	name, _, _ = strings.Cut(name, "->")
	return name
}
