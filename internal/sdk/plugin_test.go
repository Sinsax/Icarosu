package sdk_test

import (
	"testing"

	"icarosu/internal/sdk"
)

func TestValidateToolName(t *testing.T) {
	for _, name := range []string{"time_now", "a1", "x"} {
		if err := sdk.ValidateToolName(name); err != nil {
			t.Fatalf("%q rejected: %v", name, err)
		}
	}
	for _, name := range []string{"", "1x", "x-y", "x y"} {
		if err := sdk.ValidateToolName(name); err == nil {
			t.Fatalf("%q accepted", name)
		}
	}
}
