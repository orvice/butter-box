package admin

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"time"
)

// collectTimeout bounds one whole status check. It is a variable only so
// tests can shorten it.
var collectTimeout = 15 * time.Second

// Collector gathers a Snapshot from the local machine. Zero-value fields use
// the real environment; tests substitute fakes.
type Collector struct {
	// Services are the entry points to report, in display order.
	Services []ServiceSpec
	// PiBin is the configured Pi executable (PI_BIN), default "pi".
	PiBin string

	Runner   Runner
	Prober   Prober
	LookPath func(string) (string, error)
	Getenv   func(string) string
	Now      func() time.Time
}

func (c *Collector) fill() Collector {
	out := *c
	if out.Runner == nil {
		out.Runner = execRunner{}
	}
	if out.Prober == nil {
		out.Prober = loopbackProber{}
	}
	if out.LookPath == nil {
		out.LookPath = exec.LookPath
	}
	if out.Getenv == nil {
		out.Getenv = os.Getenv
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	return out
}

// Collect runs one check. It performs only local, side-effect-free reads and
// fixed `--version` runs; see the package comment.
func (c *Collector) Collect(ctx context.Context) (*Snapshot, error) {
	cc := c.fill()
	ctx, cancel := context.WithTimeout(ctx, collectTimeout)
	defer cancel()

	env := newAuthEnv(cc.Getenv)
	specs := cliSpecs(cc.PiBin)

	clis := make([]CLIStatus, len(specs))
	services := make([]ServiceStatus, len(cc.Services))
	var (
		piConfig PiConfig
		piWebVer string
		wg       sync.WaitGroup
	)
	for i, spec := range specs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			clis[i] = checkCLI(ctx, spec, env, cc.LookPath, cc.Runner)
		}()
	}
	for i, spec := range cc.Services {
		wg.Add(1)
		go func() {
			defer wg.Done()
			services[i] = observeService(ctx, spec, cc.Prober)
		}()
	}
	// File reads run beside the probes, under the same deadline: a read that
	// hangs (a stalled mount, say) cannot hold the check past it.
	wg.Add(2)
	go func() {
		defer wg.Done()
		piConfig = readPiConfig(cc.Getenv, env.home)
	}()
	go func() {
		defer wg.Done()
		piWebVer = piWebVersion(cc.LookPath)
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		// The results are incomplete, so report the failure and let the page
		// keep the previous check. Stragglers finish on their own and write
		// only to variables nothing reads any more.
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return &Snapshot{
		CheckedAt:    cc.Now(),
		Build:        buildVersion(),
		PiWebVersion: piWebVer,
		CLIs:         clis,
		Services:     services,
		Pi:           piConfig,
		Attention:    attentionOf(clis),
	}, nil
}
