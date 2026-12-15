// Package tables exposes the tables of the API schema over HTTP: GET reads, POST inserts,
// PATCH updates and DELETE deletes, always as the caller's Postgres role.
package tables

import (
	"context"
	"errors"

	"github.com/baseveo/baseveo-rest/internal/openapi"
	"github.com/baseveo/baseveo-rest/internal/query"
)

// Errors a Database returns. Lookup errors come wrapped in a *NotFoundError, statement errors in
// a *DatabaseError.
var (
	ErrTableNotFound    = errors.New("table not found")
	ErrFunctionNotFound = errors.New("function not found")
	ErrPermissionDenied = errors.New("permission denied")
	ErrConflict         = errors.New("conflict")
	ErrInvalidInput     = errors.New("invalid input")
	ErrTimeout          = errors.New("statement timeout")
	// ErrReadOnly is a write attempted by a function called with GET, which runs read-only.
	ErrReadOnly = errors.New("write in a read-only call")
	// ErrRaised is an error a function raised with ERRCODE 'PTxyz' to answer HTTP status xyz.
	ErrRaised = errors.New("raised by a function")
	// ErrNoRows and ErrMultipleRows refuse a statement that asked for a single row; Run rolls
	// it back.
	ErrNoRows       = errors.New("no row matches")
	ErrMultipleRows = errors.New("several rows match")
)

// Roles the gateway may assign. Each is a Postgres role the statement runs as.
const (
	RoleAnon          = "anon"
	RoleAuthenticated = "authenticated"
	RoleServiceRole   = "service_role"
)

// NotFoundError is a table or function that is not in the API schema, with the existing name
// closest to the one asked for, if one is close enough to be a typo.
type NotFoundError struct {
	Kind       error
	Suggestion string
}

func (notFound *NotFoundError) Error() string {
	return notFound.Kind.Error()
}

func (notFound *NotFoundError) Unwrap() error {
	return notFound.Kind
}

// DatabaseError carries Postgres's explanation of why it refused a statement. The handler
// decides which fields each caller may see: Detail can quote values of rows.
type DatabaseError struct {
	Kind    error
	Message string
	// Code is the SQLSTATE, and Reason the name Postgres gives that condition, such as
	// "unique_violation".
	Code   string
	Reason string
	Detail string
	Hint   string
	// Table, Column and Constraint name the objects Postgres reports; Columns are those of the
	// constraint, read from the catalog.
	Table      string
	Column     string
	Constraint string
	Columns    []string
	// Status is the HTTP status a function chose, for an ErrRaised error; 0 otherwise.
	Status int
}

func (databaseError *DatabaseError) Error() string {
	return databaseError.Kind.Error() + ": " + databaseError.Message
}

func (databaseError *DatabaseError) Unwrap() error {
	return databaseError.Kind
}

// Caller is who the gateway says sent the request.
type Caller struct {
	Role   string
	UserID string
	// UserMetadata and AppMetadata are the JSON objects of the caller's token, empty without one.
	UserMetadata string
	AppMetadata  string
	// Claims are every claim of the caller's token as a JSON object, empty without one.
	Claims string
}

// Database looks tables up and runs statements as a caller.
type Database interface {
	// Table describes a table or view of an exposed schema, or returns ErrTableNotFound.
	// role decides which names may be suggested.
	Table(ctx context.Context, role, schema, name string) (query.Table, error)
	// Functions describes every callable version of a function of an exposed schema, or
	// returns ErrFunctionNotFound; role decides which names may be suggested.
	Functions(ctx context.Context, role, schema, name string) ([]query.Function, error)
	// Describe lists what role may use in schema, for the OpenAPI document.
	Describe(ctx context.Context, role, schema string) (openapi.Catalog, error)
	// Run executes the statement as the caller's role and returns its JSON result.
	Run(ctx context.Context, caller Caller, statement query.Statement) (Result, error)
}

// Result is what a statement returned.
type Result struct {
	// Body is the JSON result; nil for a minimal statement.
	Body []byte
	// Rows is the number of rows in Body, for statements over a table.
	Rows int64
	// Total is the number of rows that pass a read's filters, when the read asked for a count.
	Total *int64
}
