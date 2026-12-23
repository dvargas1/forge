package alloy

import (
	"bytes"
	"context"
	"net/http"
	"os/exec"
	"time"
)

// Runner abstracts external command execution for testing.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr string, err error)
}

// HTTPDoer abstracts HTTP calls to Alloy's local endpoints (/-/ready, /-/reload).
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// System groups host-level dependencies used by Alloy operations.
type System struct {
	Runner   Runner
	LookPath func(file string) (string, error)
	HTTP     HTTPDoer
}

// DefaultSystem returns a System wired to the real OS.
func DefaultSystem() *System {
	return &System{
		Runner:   execRunner{},
		LookPath: exec.LookPath,
		HTTP:     &http.Client{Timeout: 5 * time.Second},
	}
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}
