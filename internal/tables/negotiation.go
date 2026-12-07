package tables

import (
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// supportedPreference is the only Prefer value rest honours, because it is what rest always does.
const supportedPreference = "return=representation"

// checkNegotiation refuses an Accept that rules JSON out and a Prefer that rest would not apply,
// rather than ignoring them: a client asking for CSV, or for no rows back, would otherwise get
// something else than it asked for without being told.
func checkNegotiation(writer http.ResponseWriter, request *http.Request) bool {
	if !acceptsJSON(request.Header.Values("Accept")) {
		writeResponse(writer, http.StatusNotAcceptable, errorResponse{
			Error: "not_acceptable", Reason: "unsupported_media_type", Parameter: "Accept",
			Message:  "responses are only JSON: send Accept: application/json, or no Accept header",
			Expected: []string{"application/json"},
		})
		return false
	}
	if preference := unsupportedPreference(request.Header.Values("Prefer")); preference != "" {
		writeResponse(writer, http.StatusBadRequest, errorResponse{
			Error: "invalid_query", Reason: "unsupported_preference", Parameter: "Prefer",
			Message:  "preference " + strconv.Quote(preference) + " is not supported; rest always answers with the rows concerned",
			Expected: []string{supportedPreference},
		})
		return false
	}
	return true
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

// unsupportedPreference returns the first preference other than return=representation, written
// in lower case without spaces, or "".
func unsupportedPreference(values []string) string {
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			name, setting, _ := strings.Cut(item, "=")
			preference := strings.ToLower(strings.TrimSpace(name))
			if setting = strings.ToLower(strings.TrimSpace(setting)); setting != "" {
				preference += "=" + setting
			}
			if preference != "" && preference != supportedPreference {
				return preference
			}
		}
	}
	return ""
}
