package agent

import (
	"encoding/hex"
	"fmt"
)

// railsMasterKeyProblem refuses a RAILS_MASTER_KEY that Rails cannot use.
// Rails encrypts credentials with AES-128: config/master.key holds 32
// hexadecimal characters. Any other value fails only later, in the middle of
// a build, with an error that does not name the variable.
func railsMasterKeyProblem(key, value string) error {
	if key != "RAILS_MASTER_KEY" || value == "" {
		return nil
	}
	if decoded, err := hex.DecodeString(value); err != nil || len(decoded) != 16 {
		return fmt.Errorf("RAILS_MASTER_KEY must be the 32 hexadecimal characters of config/master.key; this value has %d characters", len([]rune(value)))
	}
	return nil
}
