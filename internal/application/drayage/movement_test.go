package drayage

import (
	"testing"

	"github.com/google/uuid"
)

func TestMovementValidation(t *testing.T) {
	cases := []struct {
		name, kind, container string
		valid                 bool
	}{
		{"full from port", "PORT_TO_YARD_FULL", "ABCD1234567", true},
		{"empty to port", "YARD_TO_PORT_EMPTY", "ABCD1234567", true},
		{"without container", "YARD_TO_PORT_NO_CONTAINER", "", true},
		{"missing container", "PORT_TO_YARD_FULL", "", false},
		{"unexpected container", "YARD_TO_PORT_NO_CONTAINER", "ABCD1234567", false},
		{"unknown type", "UNKNOWN", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := Input{Key: uuid.New(), Type: tc.kind, Container: tc.container}
			if got := input.Validate() == nil; got != tc.valid {
				t.Fatalf("valid=%v, want %v", got, tc.valid)
			}
		})
	}
}
