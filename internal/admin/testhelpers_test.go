package admin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeRunner stands in for real CLIs. out maps an executable path to its
// output; a path in fail errors, a path in hang blocks until the context ends.
type fakeRunner struct {
	mu    sync.Mutex
	out   map[string]string
	fail  map[string]bool
	hang  map[string]bool
	calls []fakeCall
}

type fakeCall struct {
	path string
	args []string
}

func (f *fakeRunner) Run(ctx context.Context, path string, args []string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{path, append([]string(nil), args...)})
	f.mu.Unlock()
	if f.hang[path] {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if f.fail[path] {
		return "", errors.New("exit 1")
	}
	return f.out[path], nil
}

type fakeProber struct {
	mu      sync.Mutex
	results map[int]ProbeResult
	errs    map[int]error
	ports   []int
}

func (f *fakeProber) Probe(_ context.Context, port int) (ProbeResult, error) {
	f.mu.Lock()
	f.ports = append(f.ports, port)
	f.mu.Unlock()
	if err := f.errs[port]; err != nil {
		return ProbeResult{}, err
	}
	return f.results[port], nil
}

// installed makes LookPath find exactly the named commands under /fake/bin.
func installed(names ...string) func(string) (string, error) {
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	return func(name string) (string, error) {
		if set[name] {
			return "/fake/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixedNow() time.Time { return time.Date(2026, 12, 3, 11, 30, 0, 0, time.UTC) }

func byID(t *testing.T, s *Snapshot, id string) CLIStatus {
	t.Helper()
	for _, c := range s.CLIs {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no CLI %q in snapshot", id)
	return CLIStatus{}
}

func serviceByID(t *testing.T, s *Snapshot, id string) ServiceStatus {
	t.Helper()
	for _, sv := range s.Services {
		if sv.ID == id {
			return sv
		}
	}
	t.Fatalf("no service %q in snapshot", id)
	return ServiceStatus{}
}
