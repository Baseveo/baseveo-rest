package postgres

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOnlyErrorStatusesCanBeChosen(t *testing.T) {
	tests := []struct {
		code           string
		expectedStatus int
		expectedChosen bool
	}{
		{code: "PT402", expectedStatus: 402, expectedChosen: true},
		{code: "PT503", expectedStatus: 503, expectedChosen: true},
		{code: "PT200", expectedChosen: false},
		{code: "PT600", expectedChosen: false},
		{code: "PT499", expectedChosen: false},
		{code: "PT4A2", expectedChosen: false},
		{code: "P0001", expectedChosen: false},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			status, chosen := chosenStatus(test.code)

			assert.Equal(t, test.expectedChosen, chosen)
			assert.Equal(t, test.expectedStatus, status)
		})
	}
}
