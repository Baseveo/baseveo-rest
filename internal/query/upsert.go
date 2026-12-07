package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// upsertTarget is the quoted, comma-separated list of the columns whose conflict turns an
// insert into an update: on_conflict, or the primary key. It is empty for a plain insert.
func upsertTarget(table Table, parameters url.Values, options Options) (string, error) {
	value := parameters.Get("on_conflict")
	if options.Resolution == "" {
		if parameters.Has("on_conflict") {
			return "", &Error{
				Reason: ReasonOnConflictWithoutResolution, Parameter: "on_conflict",
				Message: "on_conflict only applies to an upsert: send Prefer: resolution=merge-duplicates or resolution=ignore-duplicates",
			}
		}
		return "", nil
	}
	if value == "" {
		if len(table.PrimaryKey) == 0 {
			return "", &Error{
				Reason: ReasonMissingConflictTarget, Parameter: "on_conflict",
				Message: fmt.Sprintf("table %q has no primary key: name its unique columns with on_conflict", table.Name),
			}
		}
		return quotedList(table.PrimaryKey), nil
	}
	var columns []string
	offset := 0
	for item := range strings.SplitSeq(value, ",") {
		name := strings.TrimSpace(item)
		column, found := table.column(name)
		if !found {
			position := positionAfter(value[:offset+strings.Index(item, name)])
			return "", unknownColumn(table, fmt.Sprintf("unknown column %q in on_conflict", name), "on_conflict", name, position)
		}
		columns = append(columns, column.Name)
		offset += len(item) + 1
	}
	return quotedList(columns), nil
}

// onConflict is the ON CONFLICT clause of an upsert writing columns (already quoted), or "" for a
// plain insert. A row of defaults only has nothing to merge, so it is left as it is.
func onConflict(target string, options Options, columns []string) string {
	if target == "" {
		return ""
	}
	if options.Resolution == ResolutionIgnore || len(columns) == 0 {
		return fmt.Sprintf(" ON CONFLICT (%s) DO NOTHING", target)
	}
	excluded := make([]string, len(columns))
	for index, column := range columns {
		excluded[index] = "EXCLUDED." + column
	}
	return fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET (%s) = ROW(%s)", target, strings.Join(columns, ", "), strings.Join(excluded, ", "))
}

// BuildPut builds the replacement of one whole row, named by eq filters on every column of
// its primary key, or its creation if it does not exist.
func BuildPut(table Table, parameters url.Values, body []byte, options Options) (Statement, error) {
	if len(table.PrimaryKey) == 0 {
		return Statement{}, &Error{
			Reason:  ReasonMissingPrimaryKey,
			Message: fmt.Sprintf("PUT needs a primary key, and table %q has none: use POST or PATCH", table.Name),
		}
	}
	selection, err := planWrite(table, parameters, options)
	if err != nil {
		return Statement{}, err
	}
	keyValues, err := putKey(table, selection.current.parameters)
	if err != nil {
		return Statement{}, err
	}
	rows, err := decodeRows(body)
	if err != nil {
		return Statement{}, err
	}
	if len(rows) != 1 || bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		return Statement{}, &Error{Reason: ReasonInvalidBody, Message: "the body must be a single JSON object", Parameter: BodyParameter}
	}
	columns, err := bodyColumns(table, rows)
	if err != nil {
		return Statement{}, err
	}
	if missing := missingColumns(table, rows[0]); len(missing) > 0 {
		return Statement{}, &Error{
			Reason: ReasonIncompleteRow, Parameter: BodyParameter, Expected: missing,
			Message: "PUT replaces the whole row: the body must set every column",
		}
	}
	for _, name := range table.PrimaryKey {
		if inBody := jsonText(rows[0][name]); inBody != keyValues[name] {
			return Statement{}, &Error{
				Reason: ReasonPrimaryKeyMismatch, Parameter: BodyParameter,
				Message: fmt.Sprintf("column %q is %s in the body but %s in the filter", name, inBody, keyValues[name]),
			}
		}
	}

	statement := &builder{}
	encodedRow, err := json.Marshal(rows[0])
	if err != nil {
		return Statement{}, fmt.Errorf("encode row: %w", err)
	}
	columnList := strings.Join(columns, ", ")
	upsert := fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM json_populate_record(NULL::%s, %s::json)%s%s",
		table.identifier(), columnList, columnList, table.identifier(), statement.bind(string(encodedRow)),
		onConflict(quotedList(table.PrimaryKey), Options{Resolution: ResolutionMerge}, columns), selection.returning)
	if statement.sql, err = statement.wrapWrite("upserted", upsert, selection); err != nil {
		return Statement{}, err
	}
	return statement.forTable(options), nil
}

// putKey reads the eq filters of a PUT, which must name every primary key column once and
// nothing else, and returns their values by column.
func putKey(table Table, parameters url.Values) (map[string]string, error) {
	invalid := func(parameter string) error {
		return &Error{
			Reason: ReasonInvalidPutFilter, Parameter: parameter, Expected: table.PrimaryKey,
			Message: "PUT names its row with one eq filter on each primary key column, and nothing else",
		}
	}
	values := map[string]string{}
	// Sorted, so that a request with several wrong filters always reports the same one.
	for _, name := range slices.Sorted(maps.Keys(parameters)) {
		if name == "select" {
			continue
		}
		value, isEqual := strings.CutPrefix(parameters.Get(name), "eq.")
		if !slices.Contains(table.PrimaryKey, name) || len(parameters[name]) != 1 || !isEqual {
			return nil, invalid(name)
		}
		values[name] = value
	}
	for _, name := range table.PrimaryKey {
		if _, found := values[name]; !found {
			return nil, invalid(name)
		}
	}
	return values, nil
}

// missingColumns lists, sorted, the columns of the table a row does not set.
func missingColumns(table Table, row map[string]json.RawMessage) []string {
	var missing []string
	for _, column := range table.Columns {
		if _, found := row[column.Name]; !found {
			missing = append(missing, column.Name)
		}
	}
	slices.Sort(missing)
	return missing
}

// jsonText writes a JSON value the way it would appear in a filter: a string without its
// quotes, anything else as written.
func jsonText(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return string(bytes.TrimSpace(raw))
}

// quotedList quotes names read from the catalog and joins them with commas.
func quotedList(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = quoteIdentifier(name)
	}
	return strings.Join(quoted, ", ")
}
