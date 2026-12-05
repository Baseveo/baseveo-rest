// Package tables exposes the tables of the API schema over HTTP: GET reads, POST inserts,
// PATCH updates and DELETE deletes, always as the caller's Postgres role.
package tables

import (
	"context"
	"errors"

	"github.com/baseveo/baseveo-rest/internal/query"
)

// Errors a Database returns. Statement errors come wrapped in a *DatabaseError.
var (
	ErrTableNotFound    = errors.New("table not found")
	ErrFunctionNotFound = errors.New("function not found")
	ErrPermissionDenied = errors.New("permission denied")
	ErrConflict         = errors.New("conflict")
	ErrInvalidInput     = errors.New("invalid input")
	ErrTimeout          = errors.New("statement timeout")
)

// Roles the gateway may assign. Each is a Postgres role the statement runs as.
const (
	RoleAnon          = "anon"
	RoleAuthenticated = "authenticated"
	RoleServiceRole   = "service_role"
)

// DatabaseError carries Postgres's explanation of why it refused a statement.
type DatabaseError struct {
	Kind    error
	Message string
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
}

// Database looks tables up and runs statements as a caller.
type Database interface {
	// Table describes a table or view of the API schema, or returns ErrTableNotFound.
	Table(ctx context.Context, name string) (query.Table, error)
	// Functions describes every callable version of a function of the API schema, or returns
	// ErrFunctionNotFound.
	Functions(ctx context.Context, name string) ([]query.Function, error)
	// Run executes the statement as the caller's role and returns its JSON result.
	Run(ctx context.Context, caller Caller, statement query.Statement) ([]byte, error)
}
