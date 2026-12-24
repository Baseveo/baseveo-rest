package query

// Options are what the request headers ask of a statement, beyond its URL parameters. The
// handler accepts only the options that make sense for the method.
type Options struct {
	// Minimal leaves the rows out of the response: the statement has no RETURNING, so the role
	// needs neither SELECT nor a read policy on the table.
	Minimal bool
	// Count asks a read for the number of rows that pass its filters.
	Count CountMode
	// Resolution turns an insert into an upsert: ResolutionMerge or ResolutionIgnore.
	Resolution string
	// Related describes another table of the schema, for the relations a select embeds.
	Related func(name string) (Table, error)
	// Single asks for exactly one row, sent as an object. A statement that does not return
	// exactly one row is rolled back.
	Single bool
}

// Resolutions of Prefer: resolution=…, for a row whose key already exists.
const (
	// ResolutionMerge updates the existing row with the columns sent.
	ResolutionMerge = "merge-duplicates"
	// ResolutionIgnore leaves the existing row as it is, and leaves it out of the response.
	ResolutionIgnore = "ignore-duplicates"
)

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
	// InRead is set when the read itself counts, in its third column, so that the page and the
	// total come from one snapshot. A function's rows are counted by a second call instead.
	InRead bool
}
