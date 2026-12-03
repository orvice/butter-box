package admin

import (
	"context"
	"fmt"
	"io"
	"net/http"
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

// Prober makes the one local, credential-free request described by
// ServiceSpec.LoopbackPort.
type Prober interface {
	Probe(ctx context.Context, port int) (statusCode int, err error)
}

const probeTimeout = 2 * time.Second

// loopbackProber sends a bare GET to the loopback interface. It carries no
// credentials, does not follow redirects, ignores proxy settings, and reads
// no body.
type loopbackProber struct{}

func (loopbackProber) Probe(ctx context.Context, port int) (int, error) {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, 0)
	return resp.StatusCode, nil
}

// observeService maps a spec to the state the page shows.
//
//   - not registered              -> not found (a configuration choice, not a fault)
//   - loopback 2xx/3xx            -> a page is reachable (login page)
//   - loopback 401/403            -> requires authentication
//   - loopback anything else      -> unknown (a 404 or 5xx or a refused
//     connection does not tell health)
//   - bearer / signature guarded  -> requires authentication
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
		if code, err := probe.Probe(ctx, spec.LoopbackPort); err == nil {
			switch {
			case code == http.StatusUnauthorized || code == http.StatusForbidden:
				st.State = EntryRequiresAuth
			case code >= 200 && code < 400:
				st.State = EntryLoginPage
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
