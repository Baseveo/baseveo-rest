package postgres

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAFunctionMayNameItsReasonInAJSONDetail(t *testing.T) {
	tests := []struct {
		name           string
		detail         string
		expectedReason string
		expectedDetail string
	}{
		{
			name: "reason and detail", detail: `{"reason":"insufficient_credit","detail":"The balance is 0."}`,
			expectedReason: "insufficient_credit", expectedDetail: "The balance is 0.",
		},
		{name: "reason alone", detail: `{"reason":"insufficient_credit"}`, expectedReason: "insufficient_credit", expectedDetail: ""},
		{name: "plain text", detail: "The balance is 0.", expectedReason: "", expectedDetail: "The balance is 0."},
		{name: "JSON without reason", detail: `{"balance":0}`, expectedReason: "", expectedDetail: `{"balance":0}`},
		{name: "reason that is not snake case", detail: `{"reason":"No Credit"}`, expectedReason: "", expectedDetail: `{"reason":"No Credit"}`},
		{name: "reason of the wrong type", detail: `{"reason":7}`, expectedReason: "", expectedDetail: `{"reason":7}`},
		{name: "empty", detail: "", expectedReason: "", expectedDetail: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reason, detail := functionReason(test.detail)

			assert.Equal(t, test.expectedReason, reason)
			assert.Equal(t, test.expectedDetail, detail)
		})
	}
}
