package query

import "strings"

// badEscapeMessage explains the escapes of a value in double quotes.
const badEscapeMessage = `in double quotes, a backslash must be followed by " or \`

// escapes lists the escapes of a value in double quotes, for errors.
var escapes = []string{`\"`, `\\`}

// escapedCharacter reads the escape that starts text, inside double quotes: \" is a quote and
// \\ a backslash. No other escape exists.
func escapedCharacter(text string) (character byte, valid bool) {
	if len(text) < 2 || (text[1] != '"' && text[1] != '\\') {
		return 0, false
	}
	return text[1], true
}

// likePattern turns the pattern of a like filter into one for LIKE with a backslash as escape:
// * is the only wildcard, \* a literal star and \\ a backslash. A backslash before any other
// character stands for itself, as do % and _.
func likePattern(value string) string {
	writer := likeWriter{backslash: `\`}
	for index := range len(value) {
		writer.read(value[index], "")
	}
	writer.end()
	return writer.pattern.String()
}

// likePatterns applies likePattern to each element of a Postgres array literal, such as
// {a*,"b,c"}. It keeps the array's own syntax as it is, so Postgres still judges it.
func likePatterns(literal string) string {
	writer := likeWriter{backslash: `\\`}
	quoted := false
	for index := 0; index < len(literal); index++ {
		character := literal[index]
		switch {
		case character == '\\' && index+1 < len(literal):
			// The array's escape: the next character belongs to the element.
			index++
			writer.read(literal[index], `\`)
		case character == '"', !quoted && strings.IndexByte("{},", character) >= 0:
			writer.end()
			writer.pattern.WriteByte(character)
			quoted = quoted != (character == '"')
		default:
			writer.read(character, "")
		}
	}
	writer.end()
	return writer.pattern.String()
}

// likeWriter writes a LIKE pattern from the characters of a like filter.
type likeWriter struct {
	pattern strings.Builder
	// backslash is how the output writes one: doubled inside an array literal.
	backslash string
	// escaping is set after a backslash whose meaning depends on the next character.
	escaping bool
}

// read adds one character. prefix is the array escape the character came with, if any.
func (writer *likeWriter) read(character byte, prefix string) {
	if writer.escaping && character == '*' {
		writer.escaping = false
		writer.pattern.WriteByte('*')
		return
	}
	if writer.escaping {
		writer.end()
		if character == '\\' {
			return
		}
	}
	switch character {
	case '\\':
		writer.escaping = true
	case '*':
		writer.pattern.WriteByte('%')
	case '%', '_':
		writer.pattern.WriteString(writer.backslash)
		writer.pattern.WriteByte(character)
	default:
		writer.pattern.WriteString(prefix)
		writer.pattern.WriteByte(character)
	}
}

// end closes a pattern, or an element of a list: a backslash left over stands for itself.
func (writer *likeWriter) end() {
	if writer.escaping {
		writer.pattern.WriteString(writer.backslash + writer.backslash)
		writer.escaping = false
	}
}
