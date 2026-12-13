package query

import (
	"errors"
	"strings"
)

// logicalParameters combine filters: or=(a.eq.1,b.eq.2), and=(…), and their negations.
var logicalParameters = []string{"or", "and", "not.or", "not.and"}

// logical turns one or/and parameter into a condition in parentheses.
func (statement *builder) logical(table Table, qualifier, name, value string) (string, error) {
	parser := &logicalParser{statement: statement, table: table, qualifier: qualifier, parameter: name, text: value}
	operator, negated := strings.CutPrefix(name, "not.")
	condition, err := parser.group(operator)
	if err != nil {
		return "", err
	}
	if parser.index != len(value) {
		return "", parser.fail("unexpected text after the list of filters", nil)
	}
	if negated {
		return "NOT " + condition, nil
	}
	return condition, nil
}

// logicalParser reads the list of an or/and parameter, keeping its place in text so that
// errors point at the character where reading failed.
type logicalParser struct {
	statement *builder
	table     Table
	qualifier string
	parameter string
	text      string
	index     int
}

func (parser *logicalParser) fail(message string, expected []string) *Error {
	return &Error{
		Reason: ReasonMalformedLogicalFilter, Message: message, Parameter: parser.parameter,
		Position: positionAfter(parser.text[:parser.index]), Expected: expected,
	}
}

// group reads "(item,item,…)" and joins the items with operator, "or" or "and".
func (parser *logicalParser) group(operator string) (string, error) {
	if !strings.HasPrefix(parser.text[parser.index:], "(") {
		return "", parser.fail(operator+" expects a list of filters such as (id.eq.1,id.eq.2)", []string{"("})
	}
	parser.index++
	var conditions []string
	for {
		condition, err := parser.item()
		if err != nil {
			return "", err
		}
		conditions = append(conditions, condition)
		if parser.index == len(parser.text) {
			return "", parser.fail("the list of filters is not closed", []string{",", ")"})
		}
		separator := parser.text[parser.index]
		parser.index++
		if separator == ')' {
			return "(" + strings.Join(conditions, " "+strings.ToUpper(operator)+" ") + ")", nil
		}
		if separator != ',' {
			parser.index--
			return "", parser.fail("filters in a list are separated by commas", []string{",", ")"})
		}
	}
}

// item reads a nested group, such as and(…) or not.or(…), or a filter: column.operator.value.
func (parser *logicalParser) item() (string, error) {
	rest := parser.text[parser.index:]
	for _, nested := range logicalParameters {
		if strings.HasPrefix(rest, nested+"(") {
			parser.index += len(nested)
			operator, negated := strings.CutPrefix(nested, "not.")
			condition, err := parser.group(operator)
			if negated && err == nil {
				condition = "NOT " + condition
			}
			return condition, err
		}
	}

	columnStart := parser.index
	name, _, found := strings.Cut(rest, ".")
	if !found || name == "" || strings.ContainsAny(name, ",()") {
		return "", parser.fail("a filter must look like column.operator.value", nil)
	}
	target, resolveErr := resolveTarget(parser.table, parser.qualifier, name, parser.parameter)
	if resolveErr != nil {
		return "", placeTargetError(resolveErr, positionAfter(parser.text[:columnStart]), parser.parameter)
	}
	parser.index += len(name) + 1
	expressionStart := parser.index
	expression := parser.expression()

	unquoted, badEscape := unquoteValue(expression)
	if badEscape >= 0 {
		parser.index = expressionStart + badEscape
		return "", parser.fail(badEscapeMessage, escapes)
	}
	condition, err := parser.statement.condition(target, unquoted)
	var queryError *Error
	if errors.As(err, &queryError) {
		queryError.Parameter = parser.parameter
		if queryError.Position > 0 {
			queryError.Position += positionAfter(parser.text[:expressionStart]) - 1
		}
	}
	return condition, err
}

// expression reads an operator and its value up to the comma or parenthesis that ends the
// filter. Parentheses of an in list and text in double quotes belong to the value; a backslash
// in quotes keeps the next character from closing them.
func (parser *logicalParser) expression() string {
	start, depth, quoted := parser.index, 0, false
	for ; parser.index < len(parser.text); parser.index++ {
		switch character := parser.text[parser.index]; {
		case character == '\\' && quoted && parser.index+1 < len(parser.text):
			parser.index++
		case character == '"':
			quoted = !quoted
		case quoted:
		case character == '(' || character == '{':
			depth++
		case character == ')' && depth == 0, character == ',' && depth == 0:
			return parser.text[start:parser.index]
		case character == ')' || character == '}':
			depth--
		}
	}
	return parser.text[start:]
}

// unquoteValue removes the double quotes around the value of a filter such as eq."a,b", which
// let it hold commas and parentheses, and reads the escapes \" and \\ between them. An in list
// reads its own quotes. badEscape is the index in expression of a backslash that starts neither
// escape, or -1.
func unquoteValue(expression string) (unquoted string, badEscape int) {
	operatorPart, value, found := strings.Cut(strings.TrimPrefix(expression, "not."), ".")
	if !found || operatorPart == "in" || len(value) < 2 || !strings.HasPrefix(value, `"`) || !strings.HasSuffix(value, `"`) {
		return expression, -1
	}
	start := len(expression) - len(value)
	var result strings.Builder
	result.WriteString(expression[:start])
	for index := start + 1; index < len(expression)-1; index++ {
		if expression[index] != '\\' {
			result.WriteByte(expression[index])
			continue
		}
		escaped, valid := escapedCharacter(expression[index:])
		if !valid {
			return "", index
		}
		result.WriteByte(escaped)
		index++
	}
	return result.String(), -1
}
