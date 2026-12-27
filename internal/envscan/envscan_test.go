package envscan

import (
	"slices"
	"strings"
	"testing"
)

// realRailsCredentials was written by Active Support 8.1 (EncryptedFile) with
// the throwaway key below; it is not any application's file.
const (
	realRailsCredentials = "PACVMqj1vbNjX7Gvm+NslcBEkh7i2dsioLMoLh8x95M0QdFsKsS8vQqF/attEQN6CnIyRcbt2qD63JA=--LIrTWXVRp1sSQ+rg--dY2v+0mlRjMx9kbGconEMg=="
	realRailsKey         = "0123456789abcdef0123456789abcdef"
)

func TestMasterKeyIsTestedAgainstAFileRailsWrote(t *testing.T) {
	for key, want := range map[string]string{
		realRailsKey:                       MasterKeyOpens,
		realRailsKey + "\n":                MasterKeyOpens,
		"":                                 MasterKeyMissing,
		"fedcba9876543210fedcba9876543210": MasterKeyWrong,
		strings.Repeat("ab", 32):           MasterKeyWrong,
		"not a key":                        MasterKeyWrong,
	} {
		if got := RailsMasterKeyState([]byte(realRailsCredentials+"\n"), key); got != want {
			t.Errorf("key of %d characters: %s, want %s", len(key), got, want)
		}
	}
	if got := RailsMasterKeyState([]byte("plain text"), realRailsKey); got != MasterKeyUnknown {
		t.Errorf("unrecognised file: %s", got)
	}
}

func find(vars []Variable, name string) *Variable {
	for i := range vars {
		if vars[i].Name == name {
			return &vars[i]
		}
	}
	return nil
}

func TestScanFindsWhatARailsApplicationNeeds(t *testing.T) {
	var s Scanner
	s.Add("config/database.yml", []byte("production:\n  primary:\n    url: <%= ENV[\"DATABASE_URL\"] %>\n  queue:\n    url: <%= ENV[\"QUEUE_DATABASE_URL\"] %>\n  pool: <%= ENV[\"POOL_SIZE\"] || 5 %>\n"))
	s.Add("config/environments/production.rb", []byte("config.hosts << ENV.fetch(\"APP_HOST\")\n# ENV.fetch(\"COMMENTED\")\nlevel = ENV.fetch(\"TRACE_LEVEL\", \"info\")\nx = ENV.fetch(\"WITH_BLOCK\") { \"d\" }\nRails.application.credentials.dig(:smtp, :password)\n"))
	s.Add("app/services/backups/crypto.rb", []byte("def self.key(value = ENV[\"BACKUP_KEY\"])\n"))
	s.Add("app/services/mailer.rb", []byte("ENV[\"STRIPE_SECRET_KEY\"]; ENV[\"MAIL_API_KEY\"]; ENV[\"RAILS_MAX_THREADS\"]\n"))
	// None of these is the running application.
	s.Add("config/deploy.yml", []byte("x: <%= ENV.fetch(\"KAMAL_REGISTRY\") %>\ny: <%= ENV.fetch(\"DEPLOY_ONLY\") %>\n"))
	s.Add("config/environments/test.rb", []byte("ENV.fetch(\"TEST_ONLY\")\n"))
	s.Add("spec/a_spec.rb", []byte("ENV.fetch(\"SPEC_ONLY\")\n"))
	s.Add("bin/setup.rb", []byte("ENV.fetch(\"BIN_ONLY\")\n"))
	s.Add("config/credentials.yml.enc", []byte(realRailsCredentials))

	vars := s.Variables()
	for _, name := range []string{"COMMENTED", "KAMAL_REGISTRY", "DEPLOY_ONLY", "TEST_ONLY", "SPEC_ONLY", "BIN_ONLY", "RAILS_MAX_THREADS"} {
		if find(vars, name) != nil {
			t.Errorf("%s reported", name)
		}
	}
	for name, want := range map[string][2]bool{
		"APP_HOST":           {true, false},
		"QUEUE_DATABASE_URL": {true, false},
		"DATABASE_URL":       {true, false},
		"POOL_SIZE":          {false, false},
		"TRACE_LEVEL":        {false, false},
		"WITH_BLOCK":         {false, false},
		"BACKUP_KEY":         {false, true},
		"STRIPE_SECRET_KEY":  {false, false},
		"MAIL_API_KEY":       {false, false},
	} {
		v := find(vars, name)
		if v == nil {
			t.Errorf("%s not found", name)
			continue
		}
		if v.Needed != want[0] || v.Secret != want[1] {
			t.Errorf("%s: needed=%v secret=%v, want %v", name, v.Needed, v.Secret, want)
		}
	}
	if v := find(vars, "BACKUP_KEY"); v == nil || !slices.Equal(v.Files, []string{"app/services/backups/crypto.rb"}) {
		t.Errorf("BACKUP_KEY files: %+v", v)
	}
	if !vars[0].Needed || vars[len(vars)-1].Needed {
		t.Errorf("needed variables are not first: %+v", vars)
	}
	file, content, read := s.RailsCredentials()
	if file != "config/credentials.yml.enc" || string(content) != realRailsCredentials || !read {
		t.Errorf("credentials: %q read=%v", file, read)
	}
}

func TestScanReadsOtherLanguages(t *testing.T) {
	var s Scanner
	s.Add("src/config.ts", []byte("const a = process.env.SESSION_SECRET\nconst b = import.meta.env.PUBLIC_SITE\n// process.env.COMMENTED\nconst c = process.env['FEED_TOKEN']\nconst d = process.env.NODE_ENV\n"))
	s.Add("main.go", []byte("x := os.Getenv(\"LISTEN_ADDR\")\n"))
	s.Add("app.py", []byte("a = os.environ[\"DJANGO_SECRET_KEY\"]\nb = os.getenv(\"OPTIONAL_FLAG\")\n"))
	s.Add("node_modules/x/index.js", []byte("process.env.DEPENDENCY_ONLY\n"))
	vars := s.Variables()
	for name, want := range map[string][2]bool{
		"SESSION_SECRET": {false, true}, "PUBLIC_SITE": {false, false}, "FEED_TOKEN": {false, false},
		"LISTEN_ADDR": {false, false}, "DJANGO_SECRET_KEY": {true, true}, "OPTIONAL_FLAG": {false, false},
	} {
		v := find(vars, name)
		if v == nil || v.Needed != want[0] || v.Secret != want[1] {
			t.Errorf("%s: %+v, want needed=%v secret=%v", name, v, want[0], want[1])
		}
	}
	for _, name := range []string{"COMMENTED", "NODE_ENV", "DEPENDENCY_ONLY"} {
		if find(vars, name) != nil {
			t.Errorf("%s reported", name)
		}
	}
}

func TestGeneratableNamesExcludeKeysSomeoneElseIssues(t *testing.T) {
	for _, name := range []string{"BACKUP_KEY", "SECRET_KEY_BASE", "ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY", "ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT", "SESSION_SECRET", "PASSWORD_PEPPER"} {
		if !Generatable(name) {
			t.Errorf("%s not offered", name)
		}
	}
	for _, name := range []string{"RAILS_MASTER_KEY", "STRIPE_SECRET_KEY", "AWS_SECRET_ACCESS_KEY", "MAPS_API_KEY", "OAUTH_CLIENT_SECRET", "LICENSE_KEY", "DATABASE_URL", "API_TOKEN", "KEYCLOAK_URL"} {
		if Generatable(name) {
			t.Errorf("%s offered", name)
		}
	}
}

// A Rails application that takes its Active Record Encryption keys from the
// environment commonly builds the three names from a list.
func TestScanExpandsNamesBuiltFromAList(t *testing.T) {
	var s Scanner
	s.Add("config/initializers/security.rb", []byte(`if Rails.env.production?
  keys = %i[primary_key deterministic_key key_derivation_salt].map do |name|
    variable = "ACTIVE_RECORD_ENCRYPTION_#{name.upcase}"
    value = ENV[variable].presence || Rails.application.credentials.dig(:active_record_encryption, name)
    raise "Missing #{variable}" if value.blank?
  end
end
`))
	s.Add("lib/unrelated.rb", []byte("label = \"REPORT_#{kind.upcase}\"\n"))
	vars := s.Variables()
	for _, name := range []string{"ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY", "ACTIVE_RECORD_ENCRYPTION_DETERMINISTIC_KEY", "ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT"} {
		if v := find(vars, name); v == nil || !v.Secret {
			t.Errorf("%s: %+v", name, v)
		}
	}
	if len(vars) != 3 {
		t.Errorf("unexpected variables: %+v", vars)
	}
}

// A Līdza application's master key is read by the framework, so the scan
// takes it from the module's requirements.
func TestScanNamesTheMasterKeyOfALidzaApplication(t *testing.T) {
	var lidza Scanner
	lidza.Add("go.mod", []byte("module example.com/towers\n\ngo 1.25\n\nrequire (\n\tgithub.com/agim/lidza v0.1.139\n\tgolang.org/x/text v0.20.0\n)\n"))
	if v := find(lidza.Variables(), "LIDZA_MASTER_KEY"); v == nil || !v.Needed || v.Files[0] != "go.mod" {
		t.Fatalf("LIDZA_MASTER_KEY: %+v", v)
	}
	var single Scanner
	single.Add("go.mod", []byte("module x\nrequire github.com/agim/lidza v0.1.139\n"))
	if find(single.Variables(), "LIDZA_MASTER_KEY") == nil {
		t.Fatal("a one-line require was missed")
	}
	var other Scanner
	other.Add("go.mod", []byte("module x\nrequire github.com/agim/lidza-deploy v0.2.150\n"))
	if len(other.Variables()) != 0 {
		t.Fatalf("another module was taken for Līdza: %+v", other.Variables())
	}
}
