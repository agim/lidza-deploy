package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Written by Active Support 8.1 with the throwaway key below (see
// internal/envscan); not any application's file.
const (
	checkRailsCredentials = "PACVMqj1vbNjX7Gvm+NslcBEkh7i2dsioLMoLh8x95M0QdFsKsS8vQqF/attEQN6CnIyRcbt2qD63JA=--LIrTWXVRp1sSQ+rg--dY2v+0mlRjMx9kbGconEMg=="
	checkRailsKey         = "0123456789abcdef0123456789abcdef"
)

func TestAgentTestsTheSavedMasterKey(t *testing.T) {
	m := testManager(t, &fakeRuntime{})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "shop"), 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "shop", ".asdf-vars")
	m.cfg.Native = &NativeHostConfig{Root: root, User: "app"}
	ask := func() string {
		state, err := m.nativeRailsMasterKeyState(NativeApplication{ID: "shop", Name: "shop", Runtime: "rails"}, checkRailsCredentials)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	for content, want := range map[string]string{
		"RAILS_MASTER_KEY=" + checkRailsKey + "\n":            "opens",
		"RAILS_MASTER_KEY=" + strings.Repeat("ab", 32) + "\n": "wrong",
		"OTHER=1\n": "missing",
	} {
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if got := ask(); got != want {
			t.Errorf("%q: %s, want %s", strings.SplitN(content, "=", 2)[0], got, want)
		}
	}
}
