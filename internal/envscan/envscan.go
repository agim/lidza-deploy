// Package envscan reads application source for the environment variables it
// uses, so an operator can be shown what an application needs before its
// first build fails on a missing one.
//
// The scan is textual. It sees that a variable is read and whether the code
// supplies a fallback; it does not see what shape a value must have.
package envscan

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// MaxFileSize bounds one scanned file; larger files are skipped.
const MaxFileSize = 512 << 10

// Variable is one environment variable the source reads.
type Variable struct {
	Name string `json:"name"`
	// Needed: the code reads it with no fallback, so it fails or misbehaves
	// without a value.
	Needed bool `json:"needed"`
	// Secret: the name looks like a key the application only needs to exist
	// (not one a third party issues), so a random value can be offered.
	Secret bool `json:"secret"`
	// Files names up to three places that read it.
	Files []string `json:"files"`
}

// Scanner accumulates the variables of the files added to it.
type Scanner struct {
	vars             map[string]*Variable
	credentialsPath  string
	credentials      []byte
	readsCredentials bool
}

var skippedDirectories = map[string]bool{
	"node_modules": true, "vendor": true, "test": true, "tests": true, "spec": true, "__tests__": true,
	".git": true, "tmp": true, "log": true, "coverage": true, "dist": true, "build": true, "docs": true,
	".github": true, ".kamal": true, ".devcontainer": true, "bin": true, "script": true, "scripts": true,
	"testdata": true, "fixtures": true, "storage": true, "public": true,
}

var sourceExtensions = map[string]string{
	".rb": "ruby", ".rake": "ruby", ".ru": "ruby", ".erb": "ruby", ".yml": "ruby", ".yaml": "ruby",
	".js": "js", ".mjs": "js", ".cjs": "js", ".ts": "js", ".tsx": "js", ".jsx": "js", ".astro": "js", ".vue": "js", ".svelte": "js",
	".go": "go", ".py": "python",
}

// railsCredentialFiles are tried in order; production's own file wins.
var railsCredentialFiles = []string{"config/credentials/production.yml.enc", "config/credentials.yml.enc"}

// Wanted reports whether a repository path is worth reading.
func Wanted(p string) bool {
	p = strings.Trim(path.Clean("/"+p), "/")
	if slices.Contains(railsCredentialFiles, p) || p == "go.mod" {
		return true
	}
	parts := strings.Split(p, "/")
	for _, dir := range parts[:len(parts)-1] {
		if skippedDirectories[dir] {
			return false
		}
	}
	name := parts[len(parts)-1]
	if _, ok := sourceExtensions[path.Ext(name)]; !ok {
		return false
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "deploy") && (strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml")),
		strings.HasPrefix(lower, "docker-compose"), strings.HasPrefix(lower, "compose."),
		strings.HasSuffix(lower, "_test.go"), strings.HasSuffix(lower, "_test.rb"), strings.HasSuffix(lower, "_spec.rb"),
		strings.Contains(lower, ".test."), strings.Contains(lower, ".spec."), strings.Contains(lower, ".config."),
		p == "config/environments/development.rb", p == "config/environments/test.rb", p == "config/ci.rb":
		return false
	}
	return true
}

var (
	rubyFetch = regexp.MustCompile(`ENV\.fetch\(\s*["']([A-Z][A-Z0-9_]*)["']\s*([,)])`)
	rubyIndex = regexp.MustCompile(`ENV\[\s*["']([A-Z][A-Z0-9_]*)["']\s*\]`)
	rubyBlock = regexp.MustCompile(`^\s*(\{|do\b)`)
	// A name built from a prefix and a list, as in
	//   %i[primary_key salt].map { |name| ENV["APP_ENCRYPTION_#{name.upcase}"] }
	rubyBuilt   = regexp.MustCompile(`"([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*_)#\{\s*[a-z_]+(?:\.to_s)?\.upcase\s*\}"`)
	rubyWords   = regexp.MustCompile(`%[iw][\[({]([a-z0-9_\s]+)[\])}]`)
	lidzaModule = regexp.MustCompile(`(?m)^\s*(require\s+)?github\.com/agim/lidza\s+v`)
	rubyCreds   = regexp.MustCompile(`\bcredentials\s*(\.\s*[a-z_]+|\[)`)
	jsDot       = regexp.MustCompile(`(?:process\.env|import\.meta\.env)\.([A-Z][A-Z0-9_]*)`)
	jsIndex     = regexp.MustCompile(`process\.env\[\s*["']([A-Z][A-Z0-9_]*)["']\s*\]`)
	goGetenv    = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\(\s*"([A-Z][A-Z0-9_]*)"\s*\)`)
	pyIndex     = regexp.MustCompile(`os\.environ\[\s*["']([A-Z][A-Z0-9_]*)["']\s*\]`)
	pyGet       = regexp.MustCompile(`os\.(?:environ\.get|getenv)\(\s*["']([A-Z][A-Z0-9_]*)["']`)
	secretName  = regexp.MustCompile(`(^|_)(SECRET|SALT|PEPPER|KEY|KEY_BASE)$`)
	issuedName  = regexp.MustCompile(`(^|_)(API|ACCESS|MASTER|LICENSE|LICENCE|SITE|PUBLIC|PRIVATE|CLIENT|PUBLISHABLE|WEBHOOK|SSH|GPG|APP|ACCOUNT|CONSUMER)_?(KEY|SECRET)(_ID)?$`)
	issuedOwner = regexp.MustCompile(`^(AWS|S3|R2|STRIPE|GITHUB|GITLAB|GOOGLE|GCP|AZURE|OPENAI|ANTHROPIC|SMTP|SENTRY|TWILIO|SENDGRID|POSTMARK|MAILGUN|CLOUDFLARE|OAUTH|SLACK|DISCORD|PAYPAL|PLAID|DATADOG|NEW_RELIC|HONEYBADGER|BUGSNAG|ROLLBAR|MAPBOX|ALGOLIA|RECAPTCHA|TURNSTILE|HCAPTCHA|VAPID)_`)
)

// ignored names are set by the platform, the shell or the framework.
var ignored = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "PWD": true, "TMPDIR": true, "SHELL": true, "LANG": true, "TZ": true,
	"HOSTNAME": true, "CI": true, "DEBUG": true, "PORT": true, "PIDFILE": true, "RAILS_ENV": true, "RACK_ENV": true,
	"NODE_ENV": true, "MODE": true, "DEV": true, "PROD": true, "SSR": true, "BASE_URL": true,
	"WEB_CONCURRENCY": true, "RAILS_MAX_THREADS": true, "RAILS_MIN_THREADS": true, "RAILS_LOG_LEVEL": true,
	"RAILS_LOG_TO_STDOUT": true, "RAILS_SERVE_STATIC_FILES": true, "SECRET_KEY_BASE_DUMMY": true,
	"JOB_CONCURRENCY": true, "DB_POOL": true, "LOG_LEVEL": true, "EDITOR": true, "VISUAL": true,
}

var ignoredPrefixes = []string{"KAMAL_", "GITHUB_", "RUBY_", "BUNDLE_", "MALLOC_", "NPM_", "DOCKER_", "LC_", "XDG_"}

func reportable(name string) bool {
	if ignored[name] {
		return false
	}
	for _, prefix := range ignoredPrefixes {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// Generatable reports whether a random value suits a variable of this name.
func Generatable(name string) bool {
	return secretName.MatchString(name) && !issuedName.MatchString(name) && !issuedOwner.MatchString(name)
}

func (s *Scanner) note(name, file string, needed bool) {
	if !reportable(name) {
		return
	}
	if s.vars == nil {
		s.vars = map[string]*Variable{}
	}
	v := s.vars[name]
	if v == nil {
		v = &Variable{Name: name, Secret: Generatable(name)}
		s.vars[name] = v
	}
	v.Needed = v.Needed || needed
	if len(v.Files) < 3 && !slices.Contains(v.Files, file) {
		v.Files = append(v.Files, file)
	}
}

// Add scans one file. Paths are slash-separated and relative to the
// application's directory.
func (s *Scanner) Add(p string, content []byte) {
	p = strings.Trim(path.Clean("/"+p), "/")
	if slices.Contains(railsCredentialFiles, p) {
		if s.credentialsPath == "" || p == railsCredentialFiles[0] {
			s.credentialsPath, s.credentials = p, slices.Clone(content)
		}
		return
	}
	if !Wanted(p) || len(content) > MaxFileSize {
		return
	}
	if p == "go.mod" {
		// A Līdza application refuses to start in production without its
		// master key; the framework reads it, not the application's code.
		if lidzaModule.Match(content) {
			s.note("LIDZA_MASTER_KEY", p, true)
		}
		return
	}
	language := sourceExtensions[path.Ext(p)]
	// A value read by a configuration file is one the application starts with.
	config := language == "ruby" && (strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml"))
	lines := strings.Split(string(content), "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch language {
		case "ruby", "python":
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
		default:
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "/*") {
				continue
			}
		}
		switch language {
		case "ruby":
			for _, m := range rubyFetch.FindAllStringSubmatchIndex(line, -1) {
				name, closer, rest := line[m[2]:m[3]], line[m[4]:m[5]], line[m[1]:]
				s.note(name, p, closer == ")" && !rubyBlock.MatchString(rest))
			}
			for _, m := range rubyIndex.FindAllStringSubmatchIndex(line, -1) {
				rest := line[m[1]:]
				fallback := strings.Contains(rest, "||") || strings.Contains(rest, ".presence") || strings.Contains(rest, "? ") || strings.Contains(rest, ".blank?") || strings.Contains(rest, ".present?")
				s.note(line[m[2]:m[3]], p, config && !fallback)
			}
			if m := rubyBuilt.FindStringSubmatch(line); m != nil {
				// The list is on the same line or just above it.
				for back := 0; back <= 3 && index-back >= 0; back++ {
					words := rubyWords.FindStringSubmatch(lines[index-back])
					if words == nil {
						continue
					}
					for _, word := range strings.Fields(words[1]) {
						s.note(m[1]+strings.ToUpper(word), p, false)
					}
					break
				}
			}
			if rubyCreds.MatchString(line) {
				s.readsCredentials = true
			}
		case "js":
			for _, m := range jsDot.FindAllStringSubmatch(line, -1) {
				s.note(m[1], p, false)
			}
			for _, m := range jsIndex.FindAllStringSubmatch(line, -1) {
				s.note(m[1], p, false)
			}
		case "go":
			for _, m := range goGetenv.FindAllStringSubmatch(line, -1) {
				s.note(m[1], p, false)
			}
		case "python":
			for _, m := range pyIndex.FindAllStringSubmatch(line, -1) {
				s.note(m[1], p, true)
			}
			for _, m := range pyGet.FindAllStringSubmatch(line, -1) {
				s.note(m[1], p, false)
			}
		}
	}
}

// Variables returns what was found: needed first, then secrets, then by name.
func (s *Scanner) Variables() []Variable {
	out := make([]Variable, 0, len(s.vars))
	for _, v := range s.vars {
		out = append(out, *v)
	}
	rank := func(v Variable) int {
		switch {
		case v.Needed:
			return 0
		case v.Secret:
			return 1
		}
		return 2
	}
	slices.SortFunc(out, func(a, b Variable) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// RailsCredentials returns the encrypted credentials file found, if any, and
// whether the source reads credentials at all.
func (s *Scanner) RailsCredentials() (file string, content []byte, read bool) {
	return s.credentialsPath, s.credentials, s.readsCredentials
}
