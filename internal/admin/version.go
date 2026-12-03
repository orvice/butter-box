package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
)

// BuildVersion is the ButterBox build version, set at link time:
//
//	go build -ldflags "-X github.com/orvice/butter-box/internal/admin.BuildVersion=<version>"
//
// When unset the version is read from the VCS information Go embeds, and
// shown as 未知 if neither is available.
var BuildVersion string

var hexRe = regexp.MustCompile(`^[0-9a-f]{12,40}$`)

// buildVersion returns the version to display.
func buildVersion() string {
	if v := strings.TrimSpace(BuildVersion); v != "" {
		return shortRevision(v)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return Unknown
	}
	var rev string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev != "" {
		rev = shortRevision(rev)
		if dirty {
			rev += "-dirty"
		}
		return rev
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	return Unknown
}

// shortRevision shortens a full commit hash and leaves any other version
// string (a tag, a date version) as given.
func shortRevision(v string) string {
	if hexRe.MatchString(v) {
		return v[:7]
	}
	return v
}

// piWebPackage is the npm package that provides the pi-web executable.
const piWebPackage = "@agegr/pi-web"

// piWebVersion reads the installed pi-web version from its package.json,
// found by resolving the pi-web executable and walking up to the package
// root. Nothing is executed. Anything unreliable is 未知.
func piWebVersion(lookPath func(string) (string, error)) string {
	bin, err := lookPath("pi-web")
	if err != nil || bin == "" {
		return Unknown
	}
	resolved, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return Unknown
	}
	dir := filepath.Dir(resolved)
	for i := 0; i < 6; i++ {
		if v, ok := readPackageVersion(filepath.Join(dir, "package.json")); ok {
			return v
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return Unknown
}

func readPackageVersion(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil || len(data) > maxConfigBytes {
		return "", false
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &pkg) != nil || pkg.Name != piWebPackage {
		return "", false
	}
	if m := versionRe.FindString(pkg.Version); m != "" && m == pkg.Version {
		return "v" + m, true
	}
	return "", false
}
