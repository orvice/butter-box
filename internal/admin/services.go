package admin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// EntryAuth says how a registered entry point protects itself.
type EntryAuth string

const (
	// AuthBearer entry points reject requests without the box bearer token.
	AuthBearer EntryAuth = "bearer"
	// AuthSignature entry points are public routes guarded by a webhook
	// signature, install secret or OAuth state.
	AuthSignature EntryAuth = "signature"
)

// ServiceSpec describes one local entry point as this instance has it
// configured. It is built from the effective configuration and the routes
// actually registered, so observing it needs no request to the service.
type ServiceSpec struct {
	ID      string
	Name    string
	Purpose string
	// Path is the local path the entry point is served on.
	Path string
	// Registered is true when this instance serves the entry point.
	Registered bool
	Auth       EntryAuth
	// LoopbackPort, when set, makes the check send one unauthenticated GET to
	// 127.0.0.1:<port>. It is used for Pi Web, whose behavior is not decided
	// by this process.
	LoopbackPort int

	// BoxMCP marks the entry other agents use to reach this box; it is shown
	// with its tool list and direction.
	BoxMCP     bool
	BoxTools   []string
	BoxPrompts []string
}

// ProbeResult is what one loopback request showed.
type ProbeResult struct {
	Status int
	// Location is the Location header of a redirect; it is never followed.
	Location string
	// LoginForm is true when a 2xx HTML response contains a password field.
	LoginForm bool
}

// Prober makes the one local, credential-free request described by
// ServiceSpec.LoopbackPort.
type Prober interface {
	Probe(ctx context.Context, port int) (ProbeResult, error)
}

const (
	probeTimeout = 2 * time.Second
	maxProbeBody = 64 << 10
	loopbackHost = "127.0.0.1"
)

// loopbackProber sends a bare GET to the loopback interface. It carries no
// credentials, does not follow redirects, ignores proxy settings, and reads
// at most maxProbeBody bytes of an HTML response to look for a password field.
type loopbackProber struct{}

func (loopbackProber) Probe(ctx context.Context, port int) (ProbeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	client := &http.Client{
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s:%d/", loopbackHost, port), nil)
	if err != nil {
		return ProbeResult{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return ProbeResult{}, err
	}
	defer resp.Body.Close()

	res := ProbeResult{Status: resp.StatusCode, Location: resp.Header.Get("Location")}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 &&
		strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody))
		res.LoginForm = passwordFieldRe.Match(body)
	}
	return res, nil
}

var passwordFieldRe = regexp.MustCompile(`(?i)<input[^>]*\btype\s*=\s*["']?password\b`)

// redirectsToLogin reports whether a redirect points at a login or sign-in
// path on this host. A redirect to anywhere else is not evidence of a login.
func redirectsToLogin(location string) bool {
	u, err := url.Parse(location)
	if err != nil {
		return false
	}
	if u.Host != "" {
		host := u.Hostname()
		if host != loopbackHost && host != "localhost" {
			return false
		}
	}
	path := strings.ToLower(u.Path)
	return strings.Contains(path, "login") || strings.Contains(path, "signin") || strings.Contains(path, "sign-in")
}

// observeService maps a spec to the state the page shows, claiming no more
// than the evidence supports.
//
//   - not registered             -> not found (a configuration choice, not a fault)
//   - loopback 401/403           -> requires authentication
//   - loopback 2xx, password field in the HTML -> login page reachable
//   - loopback 3xx to a login path on this host -> redirects to login
//   - loopback other 2xx/3xx     -> the entry responded (nothing more is known)
//   - loopback anything else     -> unknown (a 404, a 5xx or a refused
//     connection does not tell health)
//   - bearer / signature guarded -> requires authentication
//
// A 401 is reported as "requires authentication", never as healthy.
func observeService(ctx context.Context, spec ServiceSpec, probe Prober) ServiceStatus {
	st := ServiceStatus{
		ID:      spec.ID,
		Name:    spec.Name,
		Purpose: spec.Purpose,
		Path:    spec.Path,
	}
	switch {
	case !spec.Registered:
		st.State = EntryNotFound
		st.Path = ""
	case spec.LoopbackPort > 0:
		st.State = EntryUnknown
		if res, err := probe.Probe(ctx, spec.LoopbackPort); err == nil {
			switch code := res.Status; {
			case code == http.StatusUnauthorized || code == http.StatusForbidden:
				st.State = EntryRequiresAuth
			case code >= 200 && code < 300 && res.LoginForm:
				st.State = EntryLoginPage
			case code >= 300 && code < 400 && redirectsToLogin(res.Location):
				st.State = EntryLoginRedirect
			case code >= 200 && code < 400:
				st.State = EntryResponds
			}
		}
	case spec.Auth == AuthBearer || spec.Auth == AuthSignature:
		st.State = EntryRequiresAuth
	default:
		st.State = EntryUnknown
	}
	st.Label = st.State.Label()

	if spec.BoxMCP {
		st.Direction = "其他 Agent → 这台 Box"
		st.Tools = append([]string(nil), spec.BoxTools...)
		st.Prompts = append([]string(nil), spec.BoxPrompts...)
	}
	return st
}
