package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// The memory each process of an application created here may use: the
// MemoryMax of its system units (native_units.go). It is chosen when the
// application is created (default 1 GiB) and changed here; the change
// rewrites the units and restarts the application.

const (
	nativeMemoryMinMiB = 256
	nativeMemoryMaxMiB = 65536
)

// NativeMemoryView is the reply of GET and PUT /v1/native/apps/{id}/memory.
type NativeMemoryView struct {
	// MemoryMiB is the cap of each process; DefaultMiB applies when none
	// was chosen.
	MemoryMiB  int `json:"memory_mib"`
	DefaultMiB int `json:"default_mib"`
	MinMiB     int `json:"min_mib"`
	MaxMiB     int `json:"max_mib"`
	// HostMiB is the server's memory, for context.
	HostMiB   int                  `json:"host_mib,omitempty"`
	Processes []string             `json:"processes"`
	Supported bool                 `json:"supported"`
	Reason    string               `json:"reason,omitempty"`
	Apply     *SettingsApplyResult `json:"apply,omitempty"`
}

// nativeMemorySpec returns the recorded creation request the units are
// rendered from.
func (m *Manager) nativeMemorySpec(id string) (NativeCreateRequest, NativeReleasePolicy, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	policy, created := m.data.NativeCreated[id]
	spec, recorded := m.data.NativeCreatedSpecs[id]
	switch {
	case !created:
		return spec, policy, "applications adopted from existing host configuration keep the limits of their own services"
	case !recorded || len(spec.Processes) == 0:
		return spec, policy, "this application was created before its processes were recorded; redeploying does not change that, so its memory cannot be changed here"
	case policy.Runtime == "static":
		return spec, policy, "a static site has no process"
	}
	return spec, policy, ""
}

func (m *Manager) nativeMemoryView(id string) (NativeMemoryView, error) {
	if _, err := m.nativeApp(id); err != nil {
		return NativeMemoryView{}, err
	}
	spec, _, reason := m.nativeMemorySpec(id)
	view := NativeMemoryView{MemoryMiB: spec.MemoryMiB, DefaultMiB: nativeDefaultMemoryMiB, MinMiB: nativeMemoryMinMiB, MaxMiB: nativeMemoryMaxMiB, Processes: []string{}, Supported: reason == "", Reason: reason}
	if view.MemoryMiB == 0 {
		view.MemoryMiB = nativeDefaultMemoryMiB
	}
	for _, process := range spec.Processes {
		view.Processes = append(view.Processes, process.Name)
	}
	view.HostMiB = readHostMemory().TotalMiB
	return view, nil
}

// setNativeMemory changes the cap of every process of the application,
// rewrites its units and restarts it.
func (m *Manager) setNativeMemory(ctx context.Context, id string, mib int) (NativeMemoryView, error) {
	if mib < nativeMemoryMinMiB || mib > nativeMemoryMaxMiB {
		return NativeMemoryView{}, fmt.Errorf("memory per process must be between %d MiB and %d MiB", nativeMemoryMinMiB, nativeMemoryMaxMiB)
	}
	if host := readHostMemory(); host.TotalMiB > 0 && mib > host.TotalMiB {
		return NativeMemoryView{}, fmt.Errorf("the server has %d MiB of memory; a process cannot be given %d MiB", host.TotalMiB, mib)
	}
	a, err := m.nativeApp(id)
	if err != nil {
		return NativeMemoryView{}, err
	}
	if m.upgradePending() {
		return NativeMemoryView{}, errors.New("agent upgrade in progress")
	}
	nativeCreateMu.Lock()
	defer nativeCreateMu.Unlock()
	spec, policy, reason := m.nativeMemorySpec(id)
	if reason != "" {
		return NativeMemoryView{}, errors.New(reason)
	}
	m.mu.Lock()
	if m.nativeOperations[id] || m.busy(id) {
		m.mu.Unlock()
		return NativeMemoryView{}, errors.New("another operation on this application is running; change its memory after it finishes")
	}
	if m.nativeOperations == nil {
		m.nativeOperations = map[string]bool{}
	}
	m.nativeOperations[id] = true
	m.mu.Unlock()
	release := func() {
		m.mu.Lock()
		delete(m.nativeOperations, id)
		m.mu.Unlock()
	}
	previous := spec.MemoryMiB
	if previous == 0 {
		previous = nativeDefaultMemoryMiB
	}
	write := func(memory int) error {
		specs := make([]nativeUnitSpec, 0, len(spec.Processes))
		for _, process := range spec.Processes {
			specs = append(specs, nativeUnitSpec{App: id, Process: process.Name, User: nativeAppUser(id), Root: policy.Root,
				Command: process.Command, MemoryMiB: memory, CPUPercent: spec.CPUPercent, Ruby: policy.Runtime == "rails"})
		}
		_, err := m.writeNativeUnits(ctx, specs)
		return err
	}
	if err := write(mib); err != nil {
		// Leave the units as they were.
		_ = write(spec.MemoryMiB)
		release()
		return NativeMemoryView{}, fmt.Errorf("the services could not be rewritten; their memory is unchanged: %w", err)
	}
	m.mu.Lock()
	recorded := m.data.NativeCreatedSpecs[id]
	recorded.MemoryMiB = mib
	m.data.NativeCreatedSpecs[id] = recorded
	err = m.save()
	if err != nil {
		recorded.MemoryMiB = spec.MemoryMiB
		m.data.NativeCreatedSpecs[id] = recorded
	}
	m.mu.Unlock()
	if err != nil {
		_ = write(spec.MemoryMiB)
		release()
		return NativeMemoryView{}, err
	}
	release()
	log.Printf("native %s: memory per process changed from %d MiB to %d MiB", id, previous, mib)
	view, err := m.nativeMemoryView(id)
	if err != nil {
		return view, err
	}
	if mib != previous {
		apply := m.applyNativeSettings(a.ID, settingsSubject{Runtime: policy.Runtime, Native: true}, []string{"process_memory"})
		view.Apply = &apply
	}
	return view, nil
}

func (m *Manager) nativeMemoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/native/apps/{id}/memory", func(w http.ResponseWriter, r *http.Request) {
		view, err := m.nativeMemoryView(r.PathValue("id"))
		if err != nil {
			Fail(w, 409, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		JSON(w, 200, view)
	})
	mux.HandleFunc("PUT /v1/native/apps/{id}/memory", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			MemoryMiB int `json:"memory_mib"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in); err != nil {
			Fail(w, 400, errors.New("invalid request"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		view, err := m.setNativeMemory(ctx, strings.TrimSpace(r.PathValue("id")), in.MemoryMiB)
		if err != nil {
			Fail(w, 409, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		JSON(w, 200, view)
	})
}
