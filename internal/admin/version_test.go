package admin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuildVersion(t *testing.T) {
	old := BuildVersion
	t.Cleanup(func() { BuildVersion = old })

	BuildVersion = "v2026.12.02-a4f1"
	if got := buildVersion(); got != "v2026.12.02-a4f1" {
		t.Errorf("explicit version = %q", got)
	}
	BuildVersion = "3f2a9c1d4e5b6a7c8d9e0f1a2b3c4d5e6f7a8b9c"
	if got := buildVersion(); got != "3f2a9c1" {
		t.Errorf("full commit hash = %q, want a 7-character revision", got)
	}
	BuildVersion = "  "
	if got := buildVersion(); got == "" {
		t.Error("fallback must never be empty (shows 未知 at worst)")
	}
}

func TestPiWebVersion(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "lib/node_modules/@agegr/pi-web")
	writeFile(t, pkg+"/package.json", `{"name":"@agegr/pi-web","version":"0.7.3"}`)
	writeFile(t, pkg+"/bin/pi-web.js", "#!/usr/bin/env node\n")
	if err := os.MkdirAll(root+"/bin", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pkg+"/bin/pi-web.js", root+"/bin/pi-web"); err != nil {
		t.Fatal(err)
	}

	look := func(string) (string, error) { return root + "/bin/pi-web", nil }
	if got := piWebVersion(look); got != "v0.7.3" {
		t.Errorf("version = %q", got)
	}

	// Not installed.
	if got := piWebVersion(installed()); got != Unknown {
		t.Errorf("missing = %q, want 未知", got)
	}

	// A package.json of some other package, or a bogus version, is not trusted.
	other := t.TempDir()
	writeFile(t, other+"/package.json", `{"name":"something-else","version":"9.9.9"}`)
	writeFile(t, other+"/bin/pi-web", "x")
	if got := piWebVersion(func(string) (string, error) { return other + "/bin/pi-web", nil }); got != Unknown {
		t.Errorf("foreign package = %q, want 未知", got)
	}
	bad := t.TempDir()
	writeFile(t, bad+"/package.json", `{"name":"@agegr/pi-web","version":"latest; rm -rf /"}`)
	writeFile(t, bad+"/bin/pi-web", "x")
	if got := piWebVersion(func(string) (string, error) { return bad + "/bin/pi-web", nil }); got != Unknown {
		t.Errorf("bogus version = %q, want 未知", got)
	}
}
