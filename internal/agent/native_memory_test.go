package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agim/lidza-deploy/internal/buildmem"
)

// An application's memory per process is changed after creation: every unit
// is rewritten with the new cap and the change is recorded, so a later
// restore or move renders the same limit. Out-of-range values change
// nothing.
func TestApplicationMemoryCanBeChangedAfterCreation(t *testing.T) {
	f := newNativeCreateFixture(t)
	previous := readHostMemory
	readHostMemory = func() buildmem.Host { return buildmem.Host{TotalMiB: 8192, AvailableMiB: 4096} }
	t.Cleanup(func() { readHostMemory = previous })
	body := `{"id":"shop","repository":"acme/shop","branch":"main","runtime":"rails","domain":"shop.example.com","data":{},
		"processes":[{"name":"web","command":"bin/rails server","web":true},{"name":"jobs","command":"bin/jobs"}]}`
	if w := f.do(t, "POST", "/v1/native/apps", body); w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	unit := func(process string) string {
		body, err := os.ReadFile(filepath.Join(f.units, "lidza-app-shop-"+process+".service"))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	var view NativeMemoryView
	w := f.do(t, "GET", "/v1/native/apps/shop/memory", "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || !view.Supported || view.MemoryMiB != 1024 || view.HostMiB != 8192 || len(view.Processes) != 2 {
		t.Fatalf("initial view: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(unit("jobs"), "MemoryMax=1024M\n") {
		t.Fatal("the default cap is not 1 GiB")
	}
	for _, bad := range []string{`{"memory_mib":100}`, `{"memory_mib":9000}`, `nope`} {
		if w := f.do(t, "PUT", "/v1/native/apps/shop/memory", bad); w.Code == 200 {
			t.Fatalf("%s accepted", bad)
		}
	}
	if !strings.Contains(unit("web"), "MemoryMax=1024M\n") {
		t.Fatal("a refused change rewrote the units")
	}
	w = f.do(t, "PUT", "/v1/native/apps/shop/memory", `{"memory_mib":2560}`)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.MemoryMiB != 2560 || view.Apply == nil {
		t.Fatalf("change: %d %s", w.Code, w.Body)
	}
	for _, process := range []string{"web", "jobs"} {
		if body := unit(process); !strings.Contains(body, "MemoryMax=2560M\n") || !strings.Contains(body, "MemorySwapMax=0\n") {
			t.Fatalf("%s unit after the change:\n%s", process, body)
		}
	}
	if !f.ran("systemctl daemon-reload") {
		t.Fatal("systemd was not reloaded")
	}
	f.m.mu.Lock()
	recorded := f.m.data.NativeCreatedSpecs["shop"].MemoryMiB
	f.m.mu.Unlock()
	if recorded != 2560 {
		t.Fatalf("recorded memory: %d", recorded)
	}
	if !strings.Contains(view.Apply.Message, "Settings saved") {
		t.Fatalf("apply: %+v", view.Apply)
	}
	// The restart the change queued finishes before the fixture is undone.
	if view.Apply.DeploymentID != "" {
		waitDeployment(t, f.m, view.Apply.DeploymentID)
	}
}
