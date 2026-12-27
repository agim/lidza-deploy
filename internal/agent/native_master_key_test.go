package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var lidzaKeyLine = regexp.MustCompile(`(?m)^LIDZA_MASTER_KEY=([0-9a-f]{64})$`)

// A Go application created here gets its own master key; one created
// without it gets one on request, and an existing key is never replaced.
func TestLidzaApplicationsCreatedHereHaveAMasterKey(t *testing.T) {
	f := newNativeCreateFixture(t)
	create := func(id, env string) string {
		body := `{"id":"` + id + `","repository":"acme/` + id + `","branch":"main","runtime":"go","domain":"` + id + `.example.com","data":{}` + env + `}`
		if w := f.do(t, "POST", "/v1/native/apps", body); w.Code != 201 {
			t.Fatalf("create %s: %d %s", id, w.Code, w.Body)
		}
		data, err := os.ReadFile(filepath.Join(f.appsRoot, id, "shared", ".env"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first, second := lidzaKeyLine.FindStringSubmatch(create("towers", "")), lidzaKeyLine.FindStringSubmatch(create("castle", ""))
	if first == nil || second == nil || first[1] == second[1] {
		t.Fatalf("each new application needs a key of its own: %v %v", first, second)
	}
	imported := strings.Repeat("ab", 32)
	if got := lidzaKeyLine.FindStringSubmatch(create("keep", `,"env":{"LIDZA_MASTER_KEY":"`+imported+`"}`)); got == nil || got[1] != imported {
		t.Fatalf("an imported key was replaced: %v", got)
	}

	// An application created before keys were generated: the key is gone
	// from its environment, so the settings offer generation.
	envFile := filepath.Join(f.appsRoot, "towers", "shared", ".env")
	data, _ := os.ReadFile(envFile)
	if err := os.WriteFile(envFile, []byte(lidzaKeyLine.ReplaceAllString(string(data), "")), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := f.m.nativeSettings("towers")
	if err != nil || !settings.MasterKeyGenerationSupported {
		t.Fatalf("generation not offered: %v %v", settings.MasterKeyGenerationSupported, err)
	}
	apply, err := f.m.generateNativeMasterKey("towers")
	if err != nil {
		t.Fatal(err)
	}
	if apply.DeploymentID != "" {
		waitDeployment(t, f.m, apply.DeploymentID)
	}
	settings, _ = f.m.nativeSettings("towers")
	for _, entry := range settings.Environment {
		if entry.Key == "LIDZA_MASTER_KEY" && (entry.Kind != EnvironmentCredential || entry.Length != 64 || entry.Value != "") {
			t.Fatalf("the key is not shown as a masked credential: %+v", entry)
		}
	}
	data, _ = os.ReadFile(envFile)
	generated := lidzaKeyLine.FindStringSubmatch(string(data))
	if generated == nil {
		t.Fatalf("no key written:\n%s", data)
	}
	if _, err := f.m.generateNativeMasterKey("towers"); err == nil || !strings.Contains(err.Error(), "will not replace") {
		t.Fatalf("a second generation: %v", err)
	}
	data, _ = os.ReadFile(envFile)
	if again := lidzaKeyLine.FindStringSubmatch(string(data)); again == nil || again[1] != generated[1] {
		t.Fatal("the key changed")
	}
}
