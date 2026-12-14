package agent

import (
	"errors"
	"github.com/agim/lidza-deploy/internal/release"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A static site's Node.js pin: omitted, it is inherited from the serving
// release; pinned by major version, it follows the newest matching version
// installed on the server; any other change is refused.
func TestStaticSiteNodePinFollowsInstalledVersionsOfItsMajor(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	setup := func(t *testing.T, live, requested string) (base, candidate, installs string) {
		t.Helper()
		root := t.TempDir()
		base, candidate, installs = filepath.Join(root, "current"), filepath.Join(root, "candidate"), filepath.Join(root, "installs")
		for _, dir := range []string{base, candidate, filepath.Join(installs, "26.12.0"), filepath.Join(installs, "26.13.1"), filepath.Join(installs, "27.0.0"), filepath.Join(installs, "24.5.0")} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if live != "" {
			os.WriteFile(filepath.Join(base, ".node-version"), []byte(live), 0o644)
		}
		if requested != "" {
			os.WriteFile(filepath.Join(candidate, ".node-version"), []byte(requested), 0o644)
		}
		return
	}
	pin := func(t *testing.T, dir string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, ".node-version"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, c := range []struct{ name, live, requested, want string }{
		{"omitted: the serving release's version is kept", "26.12.0\n", "", "26.12.0\n"},
		{"a major pin follows the newest installed version of that major", "26.12.0\n", "26\n", "26.13.1\n"},
		{"without a trailing newline too", "26.12.0\n", "26", "26.13.1\n"},
		{"a major.minor pin stays within that minor", "26.13.1\n", "26.12", "26.12.0\n"},
		{"a major pin moves to another major installed on the server", "26.12.0\n", "27", "27.0.0\n"},
		{"a major pin on a site that had none", "", "26", "26.13.1\n"},
		{"the same exact version", "26.12.0\n", "26.12.0\n", "26.12.0\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, candidate, installs := setup(t, c.live, c.requested)
			want, err := prepareNativeRuntimePins(base, candidate, installs, uid, gid, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := pin(t, candidate); got != c.want {
				t.Fatalf("the release pins %q, want %q", got, c.want)
			}
			if err := verifyNativeRuntimePins(candidate, want); err != nil {
				t.Fatal(err)
			}
			// A build that changes the pin, or adds another, is refused.
			os.WriteFile(filepath.Join(candidate, ".node-version"), []byte("24.5.0\n"), 0o644)
			if err := verifyNativeRuntimePins(candidate, want); err == nil {
				t.Fatal("a pin the build changed was accepted")
			}
			os.WriteFile(filepath.Join(candidate, ".node-version"), []byte(c.want), 0o644)
			os.WriteFile(filepath.Join(candidate, ".tool-versions"), []byte("nodejs 24.5.0\n"), 0o644)
			if err := verifyNativeRuntimePins(candidate, want); err == nil {
				t.Fatal("a pin file the build added was accepted")
			}
		})
	}
	for _, c := range []struct{ name, live, requested, message string }{
		{"another exact version", "26.12.0\n", "26.13.1\n", "pin Node.js by major version"},
		{"an exact version on a site that had no pin", "", "26.13.1\n", "review the runtime first"},
		{"a major that is not installed", "26.12.0\n", "28", "version 28 is not installed on this host (installed: 24.5.0, 26.12.0, 26.13.1, 27.0.0)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, candidate, installs := setup(t, c.live, c.requested)
			if _, err := prepareNativeRuntimePins(base, candidate, installs, uid, gid, nil); err == nil || !strings.Contains(err.Error(), c.message) {
				t.Fatalf("error = %v, want one naming %q", err, c.message)
			}
		})
	}
	t.Run("a pin that is a symbolic link", func(t *testing.T) {
		base, candidate, installs := setup(t, "26.12.0\n", "")
		os.WriteFile(filepath.Join(candidate, "elsewhere"), []byte("26\n"), 0o644)
		os.Symlink("elsewhere", filepath.Join(candidate, ".node-version"))
		if _, err := prepareNativeRuntimePins(base, candidate, installs, uid, gid, nil); err == nil {
			t.Fatal("a symbolic link was accepted as a pin")
		}
	})
	t.Run("a new .tool-versions", func(t *testing.T) {
		base, candidate, installs := setup(t, "26.12.0\n", "26")
		os.WriteFile(filepath.Join(candidate, ".tool-versions"), []byte("nodejs 26.13.1\n"), 0o644)
		if _, err := prepareNativeRuntimePins(base, candidate, installs, uid, gid, nil); err == nil {
			t.Fatal("a new .tool-versions was accepted")
		}
	})
}

// A Node.js version the deployment account does not have is installed by
// the agent instead of failing the deploy: for a major pin, and for an
// exact version (inherited from the serving release) that went missing.
func TestStaticSiteInstallsAMissingNodeInsteadOfFailing(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	setup := func(t *testing.T, live, requested string, installed ...string) (base, candidate, installs string) {
		t.Helper()
		root := t.TempDir()
		base, candidate, installs = filepath.Join(root, "current"), filepath.Join(root, "candidate"), filepath.Join(root, "installs")
		os.MkdirAll(base, 0o755)
		os.MkdirAll(candidate, 0o755)
		for _, version := range installed {
			os.MkdirAll(filepath.Join(installs, version, "bin"), 0o755)
			os.WriteFile(filepath.Join(installs, version, "bin", "node"), []byte("#!/bin/sh\n"), 0o755)
		}
		if live != "" {
			os.WriteFile(filepath.Join(base, ".node-version"), []byte(live), 0o644)
		}
		if requested != "" {
			os.WriteFile(filepath.Join(candidate, ".node-version"), []byte(requested), 0o644)
		}
		return
	}
	for _, c := range []struct {
		name, live, requested string
		installed             []string
		asked, pinned         string
	}{
		{"a major pin with no version of that major on the server", "26.13.1\n", "26\n", []string{"20.20.2", "22.16.0", "22.23.4"}, "26", "26.14.0\n"},
		{"the serving release's version went missing", "26.12.0\n", "", []string{"22.16.0", "26.13.1"}, "26.12.0", "26.12.0\n"},
		{"a major pin the account satisfies", "26.12.0\n", "26", []string{"26.13.1"}, "", "26.13.1\n"},
		{"the serving release's version is still there", "26.13.1\n", "", []string{"26.13.1"}, "", "26.13.1\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, candidate, installs := setup(t, c.live, c.requested, c.installed...)
			var asked []string
			want, err := prepareNativeRuntimePins(base, candidate, installs, uid, gid, func(version string) (string, error) {
				asked = append(asked, version)
				if version == "26" {
					return "26.14.0", nil
				}
				return version, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(asked, ","); got != c.asked {
				t.Fatalf("installed %q, want %q", got, c.asked)
			}
			raw, _ := os.ReadFile(filepath.Join(candidate, ".node-version"))
			if string(raw) != c.pinned || verifyNativeRuntimePins(candidate, want) != nil {
				t.Fatalf("the release pins %q, want %q", raw, c.pinned)
			}
		})
	}
	// When the installer fails, the deploy fails with its reason.
	base, candidate, installs := setup(t, "26.13.1\n", "26\n")
	if _, err := prepareNativeRuntimePins(base, candidate, installs, uid, gid, func(string) (string, error) {
		return "", errors.New("no published Node.js release matches \"26\"")
	}); err == nil || !strings.Contains(err.Error(), "no published Node.js release") {
		t.Fatalf("error = %v", err)
	}
}

// The build runs the agent's own Node.js only when the account lacks the
// pinned version.
func TestStaticBuildUsesTheAgentsNodeOnlyWhenTheAccountLacksIt(t *testing.T) {
	tools := t.TempDir()
	saved := nativeToolchains
	nativeToolchains = func() release.Toolchains { return release.Toolchains{Dir: tools} }
	t.Cleanup(func() { nativeToolchains = saved })
	home, candidate := t.TempDir(), t.TempDir()
	node := func(root, version string) {
		os.MkdirAll(filepath.Join(root, version, "bin"), 0o755)
		os.WriteFile(filepath.Join(root, version, "bin", "node"), []byte("#!/bin/sh\n"), 0o755)
	}
	os.WriteFile(filepath.Join(candidate, ".node-version"), []byte("26.14.0\n"), 0o644)
	if got := nativeStaticNodePath(candidate, home); got != "" {
		t.Fatalf("a Node that is installed nowhere was put on the path: %q", got)
	}
	node(filepath.Join(tools, "node"), "26.14.0")
	if got, want := nativeStaticNodePath(candidate, home), filepath.Join(tools, "node", "26.14.0", "bin"); got != want {
		t.Fatalf("path %q, want %q", got, want)
	}
	node(filepath.Join(home, ".asdf", "installs", "nodejs"), "26.14.0")
	if got := nativeStaticNodePath(candidate, home); got != "" {
		t.Fatalf("the account has the version, yet the agent's was chosen: %q", got)
	}
}
