package tables

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/baseveo/baseveo-rest/internal/query"
)

// Identity headers set by the gateway, which removes any value a client sends.
const (
	RoleHeader   = "X-Baseveo-Role"
	UserIDHeader = "X-Baseveo-User-Id"
)

const maximumRequestBodyBytes = 1 << 20

// Handler serves the table API.
type Handler struct {
	database Database
	maxRows  int
}

// NewHandler returns the table API. Reads return at most maxRows rows.
func NewHandler(database Database, maxRows int) *Handler {
	return &Handler{database: database, maxRows: maxRows}
}

// Register mounts the routes. They have no /rest/v1 prefix: the gateway strips it before forwarding.
func (handler *Handler) Register(router *http.ServeMux) {
	router.HandleFunc("GET /{table}", handler.read)
	router.HandleFunc("POST /{table}", handler.insert)
	router.HandleFunc("PATCH /{table}", handler.update)
	router.HandleFunc("DELETE /{table}", handler.remove)
	router.HandleFunc("POST /rpc/{function}", handler.call)
}

type statementBuilder func(table query.Table, parameters url.Values, body []byte) (query.Statement, error)

// preparer looks up what a request targets and builds the statement to run.
type preparer func(request *http.Request, body []byte) (query.Statement, error)

// onTable looks the table of the path up in the catalog, then builds the statement with build.
func (handler *Handler) onTable(build statementBuilder) preparer {
	return func(request *http.Request, body []byte) (query.Statement, error) {
		table, err := handler.database.Table(request.Context(), request.PathValue("table"))
		if err != nil {
			return query.Statement{}, err
		}
		return build(table, request.URL.Query(), body)
	}
}

type errorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func (handler *Handler) read(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, http.StatusOK, false, handler.onTable(func(table query.Table, parameters url.Values, _ []byte) (query.Statement, error) {
		return query.BuildRead(table, parameters, handler.maxRows)
	}))
}

func (handler *Handler) insert(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, http.StatusCreated, true, handler.onTable(query.BuildInsert))
}

func (handler *Handler) update(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, http.StatusOK, true, handler.onTable(query.BuildUpdate))
}

func (handler *Handler) remove(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, http.StatusOK, false, handler.onTable(func(table query.Table, parameters url.Values, _ []byte) (query.Statement, error) {
		return query.BuildDelete(table, parameters)
	}))
}

// call runs a function of the API schema with the named arguments of the JSON body. Postgres
// checks that the caller's role may execute it.
func (handler *Handler) call(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, http.StatusOK, true, func(request *http.Request, body []byte) (query.Statement, error) {
		versions, err := handler.database.Functions(request.Context(), request.PathValue("function"))
		if err != nil {
			return query.Statement{}, err
		}
		return query.BuildCall(versions, request.URL.Query(), body)
	})
}

func (handler *Handler) serve(writer http.ResponseWriter, request *http.Request, successStatus int, readsBody bool, prepare preparer) {
	caller, identified := callerFrom(request)
	if !identified {
		writeError(writer, http.StatusUnauthorized, "missing_identity", "requests must come through the gateway")
		return
	}

	var body []byte
	if readsBody {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(writer, request.Body, maximumRequestBodyBytes))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(writer, http.StatusRequestEntityTooLarge, "body_too_large", "the body must not exceed 1 MiB")
			return
		}
		if err != nil {
			writeError(writer, http.StatusBadRequest, "invalid_request", "the body could not be read")
			return
		}
	}

	statement, err := prepare(request, body)
	switch {
	case errors.Is(err, ErrTableNotFound):
		writeError(writer, http.StatusNotFound, "not_found", "no table or view with this name")
		return
	case errors.Is(err, ErrFunctionNotFound):
		writeError(writer, http.StatusNotFound, "not_found", "no callable function with this name")
		return
	case errors.Is(err, query.ErrInvalidQuery):
		writeError(writer, http.StatusBadRequest, "invalid_query", err.Error())
		return
	case err != nil:
		writeInternalError(writer, request, err)
		return
	}

	result, err := handler.database.Run(request.Context(), caller, statement)
	if err != nil {
		writeDatabaseError(writer, request, err)
		return
	}

	writer.Header().Set("Content-Type", "application/json")
	// Rows may hold user-written HTML; nosniff stops browsers from rendering the JSON as a page.
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(successStatus)
	if _, err := writer.Write(result); err != nil { //nolint:gosec // JSON built by Postgres, served as application/json with nosniff
		slog.WarnContext(request.Context(), "response not written", "error", err)
	}
}

// callerFrom trusts the identity headers because only the gateway can reach this service.
func callerFrom(request *http.Request) (Caller, bool) {
	caller := Caller{Role: request.Header.Get(RoleHeader), UserID: request.Header.Get(UserIDHeader)}
	switch caller.Role {
	case RoleAnon, RoleServiceRole:
		return caller, true
	case RoleAuthenticated:
		return caller, caller.UserID != ""
	default:
		return Caller{}, false
	}
}

func writeDatabaseError(writer http.ResponseWriter, request *http.Request, err error) {
	message := "the database refused the request"
	var databaseError *DatabaseError
	if errors.As(err, &databaseError) {
		message = databaseError.Message
	}

	switch {
	case errors.Is(err, ErrPermissionDenied):
		writeError(writer, http.StatusForbidden, "permission_denied", message)
	case errors.Is(err, ErrConflict):
		writeError(writer, http.StatusConflict, "conflict", message)
	case errors.Is(err, ErrInvalidInput):
		writeError(writer, http.StatusBadRequest, "invalid_input", message)
	case errors.Is(err, ErrTimeout):
		writeError(writer, http.StatusServiceUnavailable, "statement_timeout", "the query took too long")
	default:
		writeInternalError(writer, request, err)
	}
}

func writeInternalError(writer http.ResponseWriter, request *http.Request, err error) {
	slog.ErrorContext(request.Context(), "request failed", "path", request.URL.Path, "error", err)
	writeError(writer, http.StatusInternalServerError, "internal_error", "internal error")
}

func writeError(writer http.ResponseWriter, status int, code, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(errorResponse{Error: code, Message: message}); err != nil {
		slog.Warn("error response not written", "error", err)
	}
}
