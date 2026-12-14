package agent

import (
	"strings"
	"testing"
)

func TestRailsMasterKeyMustBeTheLengthRailsUses(t *testing.T) {
	good := strings.Repeat("ab", 16)
	for _, value := range []string{"", good} {
		if err := railsMasterKeyProblem("RAILS_MASTER_KEY", value); err != nil {
			t.Fatalf("%q refused: %v", value, err)
		}
	}
	for _, value := range []string{strings.Repeat("ab", 32), "abc123", strings.Repeat("zz", 16)} {
		err := railsMasterKeyProblem("RAILS_MASTER_KEY", value)
		if err == nil || !strings.Contains(err.Error(), "32 hexadecimal characters") {
			t.Fatalf("%q accepted: %v", value, err)
		}
		if strings.Contains(err.Error(), value) {
			t.Fatalf("the error repeats the secret value")
		}
	}
	if err := railsMasterKeyProblem("OTHER_KEY", "abc"); err != nil {
		t.Fatal(err)
	}
}
