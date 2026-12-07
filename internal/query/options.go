package query

// Options are what the request headers ask of a statement, beyond its URL parameters. The
// handler accepts only the options that make sense for the method.
type Options struct {
	// Minimal leaves the rows out of the response: the statement has no RETURNING, so the role
	// needs neither SELECT nor a read policy on the table.
	Minimal bool
	// Count asks a read for the number of rows that pass its filters.
	Count CountMode
	// Single asks for exactly one row, sent as an object. A statement that does not return
	// exactly one row is rolled back.
	Single bool
}

// CountMode is how a read counts the rows that pass its filters.
type CountMode string

// Count modes of Prefer: count=…
const (
	CountNone CountMode = ""
	// CountExact counts every row the caller can see.
	CountExact CountMode = "exact"
	// CountPlanned gives the planner's estimate, without reading the table.
	CountPlanned CountMode = "planned"
	// CountEstimated counts exactly up to Count.ExactUpTo rows, and gives the estimate beyond.
	CountEstimated CountMode = "estimated"
)

// Count is how to count the rows of a read. Source is the FROM and WHERE clauses of the read,
// without ORDER BY, LIMIT or OFFSET; Arguments are the values it binds, numbered from $1.
type Count struct {
	Mode      CountMode
	Source    string
	Arguments []any
	ExactUpTo int
}
