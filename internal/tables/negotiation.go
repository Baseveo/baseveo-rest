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
	readPreferences   = preferenceValues{"count": {string(query.CountExact), string(query.CountPlanned), string(query.CountEstimated)}}
	writePreferences  = preferenceValues{"return": {"representation", "minimal"}}
	insertPreferences = preferenceValues{
		"return":     {"representation", "minimal"},
		"resolution": {query.ResolutionMerge, query.ResolutionIgnore},
	}
	callPreferences = preferenceValues{
		"return": {"representation"},
		"count":  {string(query.CountExact), string(query.CountPlanned), string(query.CountEstimated)},
	}
)

// ObjectMediaType asks for a single row, sent as a JSON object rather than an array.
const ObjectMediaType = "application/vnd.baseveo.object+json"

// negotiate reads what the headers ask of the statement. It refuses an Accept it cannot
// satisfy, a Range, and a Prefer the route would not apply, rather than ignoring them: a client
// asking for CSV, for rows 0 to 9, or for a count would otherwise get something else than it
// asked for without being told.
func negotiate(writer http.ResponseWriter, request *http.Request, kind route) (query.Options, bool) {
	single, acceptable := chooseMediaType(request.Header.Values("Accept"), kind.objects)
	if !acceptable {
		response := errorResponse{
			Error: "not_acceptable", Reason: "unsupported_media_type", Parameter: "Accept",
			Message:  "responses are only JSON: send Accept: application/json, or no Accept header",
			Expected: []string{"application/json"},
		}
		if kind.objects {
			response.Message = "responses are JSON: send Accept: application/json, or " + ObjectMediaType + " for a single row"
			response.Expected = append(response.Expected, ObjectMediaType)
		}
		writeResponse(writer, http.StatusNotAcceptable, response)
		return query.Options{}, false
	}
	if request.Header.Get("Range") != "" {
		writeResponse(writer, http.StatusBadRequest, errorResponse{
			Error: "invalid_query", Reason: "unsupported_header", Parameter: "Range",
			Message: "the Range header is not supported: paginate with the limit and offset parameters",
		})
		return query.Options{}, false
	}
	chosen, refusal := preferences(request.Header.Values("Prefer"), kind.preferences)
	if refusal != nil {
		writeResponse(writer, http.StatusBadRequest, *refusal)
		return query.Options{}, false
	}
	options := query.Options{
		Minimal: chosen["return"] == "minimal", Count: query.CountMode(chosen["count"]), Resolution: chosen["resolution"], Single: single,
	}
	if options.Minimal && options.Single {
		writeResponse(writer, http.StatusBadRequest, errorResponse{
			Error: "invalid_query", Reason: "object_with_minimal_return", Parameter: "Accept",
			Message: "return=minimal sends nothing back, so there is no object to send: drop one of the two",
		})
		return query.Options{}, false
	}
	return options, true
}

// chooseMediaType says whether the client asked for a single object, and whether it accepts
// anything rest can send. The object type must be named: a wildcard means the usual array. It
// wins over JSON when the client weighs it at least as much.
func chooseMediaType(values []string, objects bool) (single, acceptable bool) {
	jsonWeight := weightOfJSON(values)
	if objects {
		if objectWeight := weightOf(values, ObjectMediaType); objectWeight > 0 && objectWeight >= jsonWeight {
			return true, true
		}
	}
	return false, jsonWeight > 0
}

// weightOf is the quality an Accept gives a media type it names exactly, or 0.
func weightOf(values []string, wanted string) float64 {
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			mediaType, parameters, err := mime.ParseMediaType(item)
			if err != nil || mediaType != wanted {
				continue
			}
			weight, valid := quality(parameters)
			if valid {
				return weight
			}
		}
	}
	return 0
}

// quality reads the q parameter of a media range: 1 when absent.
func quality(parameters map[string]string) (float64, bool) {
	value, found := parameters["q"]
	if !found {
		return 1, true
	}
	weight, err := strconv.ParseFloat(value, 64)
	return weight, err == nil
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

// weightOfJSON applies the media range closest to application/json, as RFC 9110 orders them:
// application/json, then application/*, then */*. No Accept header accepts anything.
func weightOfJSON(values []string) float64 {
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
			weight, valid := quality(parameters)
			if !valid {
				continue
			}
			bestSpecificity, bestWeight = specificity, weight
		}
	}
	if bestSpecificity == 0 && !hasRange(values) {
		return 1
	}
	return bestWeight
}

func hasRange(values []string) bool {
	for _, value := range values {
		if strings.TrimSpace(strings.ReplaceAll(value, ",", "")) != "" {
			return true
		}
	}
	return false
}
