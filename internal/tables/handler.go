package tables

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/baseveo/baseveo-go/httperror"
	"github.com/baseveo/baseveo-go/suggest"
	"github.com/baseveo/baseveo-rest/internal/openapi"
	"github.com/baseveo/baseveo-rest/internal/query"
)

// Identity headers set by the gateway, which removes any value a client sends.
const (
	RoleHeader         = "X-Baseveo-Role"
	UserIDHeader       = "X-Baseveo-User-Id"
	UserMetadataHeader = "X-Baseveo-User-Metadata"
	AppMetadataHeader  = "X-Baseveo-App-Metadata"
	// ClaimsHeader carries every claim of the caller's token, for baseveo.jwt().
	ClaimsHeader = "X-Baseveo-Claims"
)

const maximumRequestBodyBytes = 1 << 20

// Handler serves the table API.
type Handler struct {
	database Database
	// schemas are those exposed; the first is served when a request names none.
	schemas []string
	maxRows int
}

// NewHandler returns the API over schemas, the first being the default. Reads return at most
// maxRows rows.
func NewHandler(database Database, schemas []string, maxRows int) *Handler {
	return &Handler{database: database, schemas: schemas, maxRows: maxRows}
}

// Routes returns the API. Its routes have no /rest/v1 prefix: the gateway strips it before
// forwarding. A request no route serves gets a JSON error, like every other error of the API.
func (handler *Handler) Routes() http.Handler {
	router := http.NewServeMux()
	router.HandleFunc("GET /{$}", handler.describe)
	router.HandleFunc("GET /{table}", handler.read)
	router.HandleFunc("POST /{table}", handler.insert)
	router.HandleFunc("PATCH /{table}", handler.update)
	router.HandleFunc("PUT /{table}", handler.replace)
	router.HandleFunc("DELETE /{table}", handler.remove)
	router.HandleFunc("POST /rpc/{function}", handler.call)
	router.HandleFunc("GET /rpc/{function}", handler.callReadOnly)
	return httperror.WithJSONErrors(router)
}

type statementBuilder func(table query.Table, parameters url.Values, body []byte, options query.Options) (query.Statement, error)

// preparer looks up what a request targets in schema and builds the statement to run.
type preparer func(request *http.Request, role, schema string, body []byte, options query.Options) (query.Statement, error)

// onTable looks the table of the path up in the catalog, then builds the statement with build.
func (handler *Handler) onTable(build statementBuilder) preparer {
	return func(request *http.Request, role, schema string, body []byte, options query.Options) (query.Statement, error) {
		table, err := handler.database.Table(request.Context(), role, schema, request.PathValue("table"))
		if err != nil {
			return query.Statement{}, err
		}
		options.Related = func(name string) (query.Table, error) {
			return handler.database.Table(request.Context(), role, schema, name)
		}
		return build(table, request.URL.Query(), body, options)
	}
}

// route is how a kind of request is served.
type route struct {
	successStatus int
	// minimalStatus answers a write that asked for return=minimal.
	minimalStatus int
	readsBody     bool
	preferences   preferenceValues
	// contentRange sends which rows the response holds, and how many there are when counted.
	contentRange bool
	// objects lets the client ask for a single row as an object.
	objects bool
}

var (
	readRoute   = route{successStatus: http.StatusOK, preferences: readPreferences, contentRange: true, objects: true}
	insertRoute = route{
		successStatus: http.StatusCreated, minimalStatus: http.StatusCreated, readsBody: true, preferences: insertPreferences, objects: true,
	}
	updateRoute = route{
		successStatus: http.StatusOK, minimalStatus: http.StatusNoContent, readsBody: true, preferences: writePreferences, objects: true,
	}
	deleteRoute = route{successStatus: http.StatusOK, minimalStatus: http.StatusNoContent, preferences: writePreferences, objects: true}
	callRoute   = route{successStatus: http.StatusOK, readsBody: true, preferences: callPreferences, contentRange: true, objects: true}
	// readOnlyCallRoute takes its arguments from the query string, and may not write.
	readOnlyCallRoute = route{successStatus: http.StatusOK, preferences: readPreferences, contentRange: true, objects: true}
)

// errorResponse is the error format every service shares: error and message always, every other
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
	handler.serve(writer, request, readRoute, handler.onTable(func(table query.Table, parameters url.Values, _ []byte, options query.Options) (query.Statement, error) {
		return query.BuildRead(table, parameters, handler.maxRows, options)
	}))
}

func (handler *Handler) insert(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, insertRoute, handler.onTable(query.BuildInsert))
}

func (handler *Handler) update(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, updateRoute, handler.onTable(query.BuildUpdate))
}

// replace writes a whole row named by its primary key, creating it if needed.
func (handler *Handler) replace(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, updateRoute, handler.onTable(query.BuildPut))
}

func (handler *Handler) remove(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, deleteRoute, handler.onTable(func(table query.Table, parameters url.Values, _ []byte, options query.Options) (query.Statement, error) {
		return query.BuildDelete(table, parameters, options)
	}))
}

// call runs a function of the API schema with the arguments of the body. Postgres checks that
// the caller's role may execute it.
func (handler *Handler) call(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, callRoute, handler.onFunction(false))
}

// callReadOnly runs a function with the arguments of the query string, in a read-only
// transaction.
func (handler *Handler) callReadOnly(writer http.ResponseWriter, request *http.Request) {
	handler.serve(writer, request, readOnlyCallRoute, handler.onFunction(true))
}

func (handler *Handler) onFunction(readOnly bool) preparer {
	return func(request *http.Request, role, schema string, body []byte, options query.Options) (query.Statement, error) {
		versions, err := handler.database.Functions(request.Context(), role, schema, request.PathValue("function"))
		if err != nil {
			return query.Statement{}, err
		}
		return query.BuildCall(query.CallRequest{
			Versions: versions, ReadOnly: readOnly, Parameters: request.URL.Query(), Body: body,
			MaxRows: handler.maxRows, Options: options,
		})
	}
}

func (handler *Handler) serve(writer http.ResponseWriter, request *http.Request, kind route, prepare preparer) {
	caller, identified := callerFrom(request)
	if !identified {
		writeError(writer, http.StatusUnauthorized, "missing_identity", "requests must come through the gateway")
		return
	}
	options, negotiated := negotiate(writer, request, kind)
	if !negotiated {
		return
	}
	schema, chosen := handler.chooseSchema(writer, request)
	if !chosen {
		return
	}

	var body []byte
	if kind.readsBody {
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

	statement, err := prepare(request, caller.Role, schema, body, options)
	if err != nil {
		writePreparationError(writer, request, err)
		return
	}

	result, err := handler.database.Run(request.Context(), caller, statement)
	if err != nil {
		writeDatabaseError(writer, request, caller, err)
		return
	}

	if statement.Minimal {
		writer.WriteHeader(kind.minimalStatus)
		return
	}
	if kind.contentRange && statement.CountsRows {
		writer.Header().Set("Content-Range", contentRange(statement.Offset, result))
	}
	body, contentType := result.Body, "application/json"
	if statement.Single {
		// Run made sure there is exactly one row: the array is [row].
		body, contentType = singleRow(result.Body), ObjectMediaType
	}
	writer.Header().Set("Content-Type", contentType)
	// Rows may hold user-written HTML; nosniff stops browsers from rendering the JSON as a page.
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(kind.successStatus)
	if _, err := writer.Write(body); err != nil { //nolint:gosec // JSON built by Postgres, served as application/json with nosniff
		slog.WarnContext(request.Context(), "response not written", "error", err)
	}
}

// singleRow takes the only element out of a JSON array of one row.
func singleRow(array []byte) []byte {
	trimmed := bytes.TrimSpace(array)
	return bytes.TrimSpace(trimmed[1 : len(trimmed)-1])
}

// contentRange writes which rows a read returns, counted from 0, and how many pass its
// filters: "0-19/134", "*/0" when none came back, and "*" for a total not asked for.
func contentRange(offset int, result Result) string {
	total := "*"
	if result.Total != nil {
		total = strconv.FormatInt(*result.Total, 10)
	}
	if result.Rows == 0 {
		return "*/" + total
	}
	return strconv.Itoa(offset) + "-" + strconv.FormatInt(int64(offset)+result.Rows-1, 10) + "/" + total
}

// callerFrom trusts the identity headers because only the gateway can reach this service.
func callerFrom(request *http.Request) (Caller, bool) {
	caller := Caller{
		Role:         request.Header.Get(RoleHeader),
		UserID:       request.Header.Get(UserIDHeader),
		UserMetadata: request.Header.Get(UserMetadataHeader),
		AppMetadata:  request.Header.Get(AppMetadataHeader),
		Claims:       request.Header.Get(ClaimsHeader),
	}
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

// raiseExceptionCode is the SQLSTATE of RAISE EXCEPTION without an ERRCODE. Its detail, like
// that of an ErrRaised error, is written by the function's author for the caller, so it reaches
// every caller.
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
		if caller.Role == RoleServiceRole || databaseError.Code == raiseExceptionCode || errors.Is(err, ErrRaised) {
			response.Detail = databaseError.Detail
		}
	}

	switch {
	case errors.Is(err, ErrNoRows):
		writeResponse(writer, http.StatusNotFound, errorResponse{Error: "not_found", Reason: "no_rows", Message: "no row matches the request"})
	case errors.Is(err, ErrMultipleRows):
		writeResponse(writer, http.StatusNotAcceptable, errorResponse{
			Error: "not_acceptable", Reason: "multiple_rows",
			Message: "several rows match the request, and a single object was asked for: nothing was changed",
		})
	case errors.Is(err, ErrRaised) && databaseError != nil:
		response.Error = statusErrorName(databaseError.Status)
		writeResponse(writer, databaseError.Status, response)
	case errors.Is(err, ErrPermissionDenied):
		response.Error = "permission_denied"
		writeResponse(writer, http.StatusForbidden, response)
	case errors.Is(err, ErrConflict):
		response.Error = "conflict"
		writeResponse(writer, http.StatusConflict, response)
	case errors.Is(err, ErrInvalidInput):
		response.Error = "invalid_input"
		writeResponse(writer, http.StatusBadRequest, response)
	case errors.Is(err, ErrReadOnly):
		response.Error = "method_not_allowed"
		response.Message = "the function writes, and calls made with GET are read-only: call it with POST (" + response.Message + ")"
		writer.Header().Set("Allow", http.MethodPost)
		writeResponse(writer, http.StatusMethodNotAllowed, response)
	case errors.Is(err, ErrTimeout):
		response.Error = "statement_timeout"
		response.Message = "the query took too long"
		writeResponse(writer, http.StatusServiceUnavailable, response)
	default:
		writeInternalError(writer, request, err)
	}
}

// statusErrorName names an error after its HTTP status, such as payment_required for 402.
func statusErrorName(status int) string {
	words := strings.FieldsFunc(strings.ToLower(http.StatusText(status)), func(character rune) bool {
		return !unicode.IsLetter(character) && !unicode.IsDigit(character) && character != '\''
	})
	return strings.ReplaceAll(strings.Join(words, "_"), "'", "")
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

// chooseSchema reads the schema a request names: Accept-Profile for reads, Content-Profile for
// writes and calls, as PostgREST does. A request that names none gets the first exposed
// schema. The response names the schema served in Content-Profile.
func (handler *Handler) chooseSchema(writer http.ResponseWriter, request *http.Request) (string, bool) {
	header := "Content-Profile"
	if request.Method == http.MethodGet || request.Method == http.MethodHead {
		header = "Accept-Profile"
	}
	schema := request.Header.Get(header)
	if schema == "" {
		schema = handler.schemas[0]
	}
	if !slices.Contains(handler.schemas, schema) {
		writeResponse(writer, http.StatusNotAcceptable, errorResponse{
			Error: "not_acceptable", Reason: "unknown_schema", Parameter: header,
			Message:    fmt.Sprintf("schema %q is not exposed", schema),
			Expected:   handler.schemas,
			Suggestion: suggest.Closest(schema, handler.schemas),
		})
		return "", false
	}
	writer.Header().Set("Content-Profile", schema)
	return schema, true
}

// describe answers the OpenAPI document of the schema named by Accept-Profile, limited to what
// the caller's role may use.
func (handler *Handler) describe(writer http.ResponseWriter, request *http.Request) {
	caller, identified := callerFrom(request)
	if !identified {
		writeError(writer, http.StatusUnauthorized, "missing_identity", "requests must come through the gateway")
		return
	}
	schema, chosen := handler.chooseSchema(writer, request)
	if !chosen {
		return
	}
	catalog, err := handler.database.Describe(request.Context(), caller.Role, schema)
	if err != nil {
		writeInternalError(writer, request, err)
		return
	}
	document, err := json.Marshal(openapi.Document(catalog))
	if err != nil {
		writeInternalError(writer, request, fmt.Errorf("encode the OpenAPI document: %w", err))
		return
	}
	writer.Header().Set("Content-Type", openapi.MediaType)
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.WriteHeader(http.StatusOK)
	if _, err := writer.Write(document); err != nil {
		slog.WarnContext(request.Context(), "response not written", "error", err)
	}
}
