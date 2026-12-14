package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Written by Active Support 8.1 with the throwaway key below (see
// internal/envscan); not any application's file.
const (
	hintRailsCredentials = "PACVMqj1vbNjX7Gvm+NslcBEkh7i2dsioLMoLh8x95M0QdFsKsS8vQqF/attEQN6CnIyRcbt2qD63JA=--LIrTWXVRp1sSQ+rg--dY2v+0mlRjMx9kbGconEMg=="
	hintRailsKey         = "0123456789abcdef0123456789abcdef"
)

func TestFailedStepNamesWhatTheEnvironmentLacks(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"config/database.yml":             "production:\n  queue:\n    url: <%= ENV[\"QUEUE_DATABASE_URL\"] %>\n",
		"config/initializers/security.rb": "Rails.application.credentials.dig(:encryption, :primary_key)\nENV.fetch(\"APP_HOST\")\n",
		"app/services/backups/crypto.rb":  "ENV[\"BACKUP_KEY\"]\n",
		"config/credentials.yml.enc":      hintRailsCredentials,
		"vendor/bundle/gem/lib/gem.rb":    "ENV.fetch(\"GEM_ONLY\")\n",
		"node_modules/pkg/index.js":       "process.env.PACKAGE_SECRET\n",
		".toolchain/lib/tool.rb":          "ENV.fetch(\"TOOL_ONLY\")\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wrong := strings.Repeat("ab", 32)
	got := strings.Join(environmentHint(dir, []string{"APP_HOST=shop.example.com", "RAILS_MASTER_KEY=" + wrong}), "\n")
	for _, want := range []string{"RAILS_MASTER_KEY does not open config/credentials.yml.enc", "not set: QUEUE_DATABASE_URL", "not set: BACKUP_KEY"} {
		if !strings.Contains(got, want) {
			t.Errorf("hint lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"APP_HOST", "GEM_ONLY", "PACKAGE_SECRET", "TOOL_ONLY", wrong} {
		if strings.Contains(got, unwanted) {
			t.Errorf("hint mentions %q:\n%s", unwanted, got)
		}
	}
	if got := environmentHint(dir, []string{"RAILS_MASTER_KEY=" + hintRailsKey, "QUEUE_DATABASE_URL=x", "BACKUP_KEY=y", "APP_HOST=z"}); len(got) != 0 {
		t.Errorf("a complete environment still got a hint: %v", got)
	}
	if got := strings.Join(environmentHint(dir, []string{"QUEUE_DATABASE_URL=x", "BACKUP_KEY=y", "APP_HOST=z"}), "\n"); !strings.Contains(got, "RAILS_MASTER_KEY is not set") {
		t.Errorf("a missing master key was not named: %s", got)
	}
}
