package release

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agim/lidza-deploy/internal/envscan"
)

const (
	hintScanFiles = 8000
	hintScanSize  = 48 << 20
	hintNames     = 12
)

// environmentHint reads a release's source after a step failed and names what
// the code needs from its environment and does not have: a Rails master key
// that does not open the committed credentials, and variables read with no
// fallback that are not set. Framework errors for these rarely name the
// variable. It returns log lines without values; none when nothing is found.
func environmentHint(dir string, env []string) []string {
	set := map[string]string{}
	for _, entry := range env {
		if name, value, ok := strings.Cut(entry, "="); ok {
			set[name] = value
		}
	}
	var scanner envscan.Scanner
	files, total := 0, int64(0)
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		relative, _ := filepath.Rel(dir, path)
		relative = filepath.ToSlash(relative)
		if d.IsDir() {
			// Dependencies and tool directories are not the application.
			if relative != "." && (strings.HasPrefix(d.Name(), ".") || !envscan.Wanted(relative+"/probe.rb")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !envscan.Wanted(relative) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > envscan.MaxFileSize {
			return nil
		}
		if files >= hintScanFiles || total+info.Size() > hintScanSize {
			return filepath.SkipAll
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		files++
		total += int64(len(content))
		scanner.Add(relative, content)
		return nil
	})
	var lines []string
	if file, content, read := scanner.RailsCredentials(); file != "" {
		switch state := envscan.RailsMasterKeyState(content, set["RAILS_MASTER_KEY"]); {
		case state == envscan.MasterKeyWrong:
			lines = append(lines, "RAILS_MASTER_KEY does not open "+file+": set the 32 characters of this repository's config/master.key in Environment")
		case state == envscan.MasterKeyMissing && read:
			lines = append(lines, "the code reads "+file+" and RAILS_MASTER_KEY is not set: set the 32 characters of this repository's config/master.key in Environment")
		}
	}
	var needed, keys []string
	for _, v := range scanner.Variables() {
		if _, ok := set[v.Name]; ok {
			continue
		}
		switch {
		case v.Needed:
			needed = append(needed, v.Name)
		case v.Secret:
			keys = append(keys, v.Name)
		}
	}
	list := func(names []string) string {
		slices.Sort(names)
		if len(names) > hintNames {
			names = append(names[:hintNames:hintNames], "…")
		}
		return strings.Join(names, ", ")
	}
	if len(needed) > 0 {
		lines = append(lines, "the code reads these variables with no fallback and they are not set: "+list(needed))
	}
	if len(keys) > 0 {
		lines = append(lines, "the code also reads these keys, which are not set: "+list(keys))
	}
	return lines
}
