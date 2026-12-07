package tables

import (
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/baseveo/baseveo-rest/internal/query"
)

// preferenceValues lists, for each Prefer preference a route applies, the values it accepts.
type preferenceValues map[string][]string

// Preferences of each kind of route (decisions 0016 and 0017). Anything else is refused.
var (
	readPreferences  = preferenceValues{"count": {string(query.CountExact), string(query.CountPlanned), string(query.CountEstimated)}}
	writePreferences = preferenceValues{"return": {"representation", "minimal"}}
	callPreferences  = preferenceValues{"return": {"representation"}}
)

// negotiate reads what the headers ask of the statement. It refuses an Accept that rules JSON
// out, a Range, and a Prefer the route would not apply, rather than ignoring them: a client
// asking for CSV, for rows 0 to 9, or for a count would otherwise get something else than it
// asked for without being told.
func negotiate(writer http.ResponseWriter, request *http.Request, accepted preferenceValues) (query.Options, bool) {
	if !acceptsJSON(request.Header.Values("Accept")) {
		writeResponse(writer, http.StatusNotAcceptable, errorResponse{
			Error: "not_acceptable", Reason: "unsupported_media_type", Parameter: "Accept",
			Message:  "responses are only JSON: send Accept: application/json, or no Accept header",
			Expected: []string{"application/json"},
		})
		return query.Options{}, false
	}
	if request.Header.Get("Range") != "" {
		writeResponse(writer, http.StatusBadRequest, errorResponse{
			Error: "invalid_query", Reason: "unsupported_header", Parameter: "Range",
			Message: "the Range header is not supported: paginate with the limit and offset parameters",
		})
		return query.Options{}, false
	}
	chosen, refusal := preferences(request.Header.Values("Prefer"), accepted)
	if refusal != nil {
		writeResponse(writer, http.StatusBadRequest, *refusal)
		return query.Options{}, false
	}
	return query.Options{Minimal: chosen["return"] == "minimal", Count: query.CountMode(chosen["count"])}, true
}

// preferences reads Prefer: name=value items separated by commas, case and spaces ignored. It
// refuses a preference the route does not accept, and the same preference with two values.
func preferences(values []string, accepted preferenceValues) (map[string]string, *errorResponse) {
	chosen := map[string]string{}
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			name, setting, _ := strings.Cut(item, "=")
			name, setting = strings.ToLower(strings.TrimSpace(name)), strings.ToLower(strings.TrimSpace(setting))
			if name == "" {
				continue
			}
			preference := name
			if setting != "" {
				preference += "=" + setting
			}
			if !slices.Contains(accepted[name], setting) {
				return nil, &errorResponse{
					Error: "invalid_query", Reason: "unsupported_preference", Parameter: "Prefer",
					Message:  "preference " + strconv.Quote(preference) + " is not supported on this request",
					Expected: acceptedList(accepted),
				}
			}
			if previous, found := chosen[name]; found && previous != setting {
				return nil, &errorResponse{
					Error: "invalid_query", Reason: "conflicting_preferences", Parameter: "Prefer",
					Message: "preferences " + strconv.Quote(name+"="+previous) + " and " + strconv.Quote(preference) + " contradict each other",
				}
			}
			chosen[name] = setting
		}
	}
	return chosen, nil
}

// acceptedList writes the accepted preferences as name=value, sorted.
func acceptedList(accepted preferenceValues) []string {
	var list []string
	for name, settings := range accepted {
		for _, setting := range settings {
			list = append(list, name+"="+setting)
		}
	}
	slices.Sort(list)
	return list
}

// jsonRangeSpecificity ranks the media ranges that include application/json; others rank 0.
var jsonRangeSpecificity = map[string]int{"application/json": 3, "application/*": 2, "*/*": 1}

// acceptsJSON applies the media range closest to application/json, as RFC 9110 orders them:
// application/json, then application/*, then */*. No Accept header accepts anything.
func acceptsJSON(values []string) bool {
	bestSpecificity, bestWeight := 0, 0.0
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(item) == "" {
				continue
			}
			mediaType, parameters, err := mime.ParseMediaType(item)
			if err != nil {
				// A range that cannot be read decides nothing.
				continue
			}
			specificity := jsonRangeSpecificity[mediaType]
			if specificity <= bestSpecificity {
				continue
			}
			weight := 1.0
			if quality, found := parameters["q"]; found {
				weight, err = strconv.ParseFloat(quality, 64)
				if err != nil {
					continue
				}
			}
			bestSpecificity, bestWeight = specificity, weight
		}
	}
	if bestSpecificity == 0 {
		// Either no Accept at all, or only ranges that exclude JSON.
		return !hasRange(values)
	}
	return bestWeight > 0
}

func hasRange(values []string) bool {
	for _, value := range values {
		if strings.TrimSpace(strings.ReplaceAll(value, ",", "")) != "" {
			return true
		}
	}
	return false
}
