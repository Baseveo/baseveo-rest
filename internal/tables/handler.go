package tables

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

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

// Routes returns the API. Its routes have no /rest/v1 prefix: the gateway strips it before
// forwarding. A request no route serves gets a JSON error, like every other error of the API.
func (handler *Handler) Routes() http.Handler {
	router := http.NewServeMux()
	router.HandleFunc("GET /{table}", handler.read)
	router.HandleFunc("POST /{table}", handler.insert)
	router.HandleFunc("PATCH /{table}", handler.update)
	router.HandleFunc("DELETE /{table}", handler.remove)
	router.HandleFunc("POST /rpc/{function}", handler.call)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, pattern := router.Handler(request); pattern != "" {
			router.ServeHTTP(writer, request)
			return
		}
		writeUnmatched(writer, request, router)
	})
}

// writeUnmatched lets the router decide between 404 and 405, and which methods to put in
// Allow, then answers in JSON instead of the router's plain text.
func writeUnmatched(writer http.ResponseWriter, request *http.Request, router *http.ServeMux) {
	outcome := &statusRecorder{header: http.Header{}}
	router.ServeHTTP(outcome, request)
	switch outcome.status {
	case http.StatusNotFound:
		writeResponse(writer, http.StatusNotFound, errorResponse{
			Error:   "not_found",
			Reason:  "unknown_route",
			Message: "no route " + request.Method + " " + request.URL.Path,
		})
	case http.StatusMethodNotAllowed:
		allow := outcome.header.Get("Allow")
		writer.Header().Set("Allow", allow)
		writeResponse(writer, http.StatusMethodNotAllowed, errorResponse{
			Error:    "method_not_allowed",
			Message:  request.Method + " is not accepted on " + request.URL.Path,
			Expected: strings.Split(allow, ", "),
		})
	default:
		// Redirects to the clean form of a path: nothing to translate.
		router.ServeHTTP(writer, request)
	}
}

// statusRecorder keeps the status and headers a handler writes, and drops its body.
type statusRecorder struct {
	header http.Header
	status int
}

func (recorder *statusRecorder) Header() http.Header { return recorder.header }

func (recorder *statusRecorder) WriteHeader(status int) { recorder.status = status }

func (recorder *statusRecorder) Write(body []byte) (int, error) {
	if recorder.status == 0 {
		recorder.status = http.StatusOK
	}
	return len(body), nil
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

// errorResponse is the error format of decision 0016: error and message always, every other
// field only when it has a value.
type errorResponse struct {
	Error      string   `json:"error"`
	Reason     string   `json:"reason,omitempty"`
	Message    string   `json:"message"`
	Code       string   `json:"code,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	Hint       string   `json:"hint,omitempty"`
	Table      string   `json:"table,omitempty"`
	Column     string   `json:"column,omitempty"`
	Constraint string   `json:"constraint,omitempty"`
	Columns    []string `json:"columns,omitempty"`
	Parameter  string   `json:"parameter,omitempty"`
	Position   int      `json:"position,omitempty"`
	Expected   []string `json:"expected,omitempty"`
	Suggestion string   `json:"suggestion,omitempty"`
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
	if err != nil {
		writePreparationError(writer, request, err)
		return
	}

	result, err := handler.database.Run(request.Context(), caller, statement)
	if err != nil {
		writeDatabaseError(writer, request, caller, err)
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

// writePreparationError reports why a request could not become a statement: an unknown table or
// function, or parameters that do not make a valid query.
func writePreparationError(writer http.ResponseWriter, request *http.Request, err error) {
	var suggestion string
	var notFound *NotFoundError
	if errors.As(err, &notFound) {
		suggestion = notFound.Suggestion
	}
	var queryError *query.Error

	switch {
	case errors.Is(err, ErrTableNotFound):
		writeResponse(writer, http.StatusNotFound, errorResponse{
			Error: "not_found", Reason: "unknown_table", Message: "no table or view with this name", Suggestion: suggestion,
		})
	case errors.Is(err, ErrFunctionNotFound):
		writeResponse(writer, http.StatusNotFound, errorResponse{
			Error: "not_found", Reason: "unknown_function", Message: "no callable function with this name", Suggestion: suggestion,
		})
	case errors.As(err, &queryError):
		writeResponse(writer, http.StatusBadRequest, errorResponse{
			Error:      "invalid_query",
			Reason:     queryError.Reason,
			Message:    queryError.Error(),
			Parameter:  queryError.Parameter,
			Position:   queryError.Position,
			Expected:   queryError.Expected,
			Suggestion: queryError.Suggestion,
		})
	default:
		writeInternalError(writer, request, err)
	}
}

// raiseExceptionCode is the SQLSTATE of RAISE EXCEPTION without an ERRCODE. Its detail is
// written by the function's author for the caller, so it reaches every caller.
const raiseExceptionCode = "P0001"

func writeDatabaseError(writer http.ResponseWriter, request *http.Request, caller Caller, err error) {
	response := errorResponse{Message: "the database refused the request"}
	var databaseError *DatabaseError
	if errors.As(err, &databaseError) {
		response = errorResponse{
			Reason:     databaseError.Reason,
			Message:    databaseError.Message,
			Code:       databaseError.Code,
			Hint:       databaseError.Hint,
			Table:      databaseError.Table,
			Column:     databaseError.Column,
			Constraint: databaseError.Constraint,
			Columns:    databaseError.Columns,
		}
		// Postgres details quote row values, such as "Failing row contains (...)", including
		// values a trigger set or rows that row-level security hides from the caller.
		if caller.Role == RoleServiceRole || databaseError.Code == raiseExceptionCode {
			response.Detail = databaseError.Detail
		}
	}

	switch {
	case errors.Is(err, ErrPermissionDenied):
		response.Error = "permission_denied"
		writeResponse(writer, http.StatusForbidden, response)
	case errors.Is(err, ErrConflict):
		response.Error = "conflict"
		writeResponse(writer, http.StatusConflict, response)
	case errors.Is(err, ErrInvalidInput):
		response.Error = "invalid_input"
		writeResponse(writer, http.StatusBadRequest, response)
	case errors.Is(err, ErrTimeout):
		response.Error = "statement_timeout"
		response.Message = "the query took too long"
		writeResponse(writer, http.StatusServiceUnavailable, response)
	default:
		writeInternalError(writer, request, err)
	}
}

func writeInternalError(writer http.ResponseWriter, request *http.Request, err error) {
	slog.ErrorContext(request.Context(), "request failed", "path", request.URL.Path, "error", err)
	writeError(writer, http.StatusInternalServerError, "internal_error", "internal error")
}

func writeError(writer http.ResponseWriter, status int, code, message string) {
	writeResponse(writer, status, errorResponse{Error: code, Message: message})
}

func writeResponse(writer http.ResponseWriter, status int, response errorResponse) {
	writer.Header().Set("Content-Type", "application/json")
	// Messages may quote the request, such as its path; nosniff keeps browsers from rendering them.
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(response); err != nil {
		slog.Warn("error response not written", "error", err)
	}
}
