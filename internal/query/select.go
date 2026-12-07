package query

import (
	"fmt"
	"strings"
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
	for parser.index < len(parser.text) && !strings.ContainsRune(",():!", rune(parser.text[parser.index])) {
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
			if qualifier == "" {
				columns = append(columns, "*")
			} else {
				columns = append(columns, qualifier+".*")
			}
			continue
		}
		column, found := table.column(item.name)
		if !found {
			return nil, unknownColumn(table, fmt.Sprintf("unknown column %q in select", item.name), "select", item.name, item.position)
		}
		expression := columnReference(qualifier, column.Name)
		if item.alias != "" {
			expression += " AS " + quoteIdentifier(item.alias)
		}
		columns = append(columns, expression)
	}
	return columns, nil
}
