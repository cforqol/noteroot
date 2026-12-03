package git

import (
	"context"
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

var pkgLog atomic.Pointer[slog.Logger]

// SetLogger installs the logger this package traces through at Debug.
// nil disables tracing.
func SetLogger(l *slog.Logger) { pkgLog.Store(l) }

// maxTracedArgs bounds the argument text of one trace line; a commit
// message is an argument.
const maxTracedArgs = 512

func clipArgs(args []string) string {
	s := strings.Join(args, " ")
	if len(s) > maxTracedArgs {
		return s[:maxTracedArgs] + "..."
	}
	return s
}

// bounded derives the context a request-triggered git command runs under:
// ctx's values (the request id the trace line carries) with its own
// timeout, and deliberately none of ctx's cancellation. These commands
// ran detached from the request before the id was threaded through, and
// a client that hangs up mid-commit must not leave a half-finished
// import or a killed bundle behind.
func bounded(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// gitCmd is one git invocation in a repository. Running it through
// Run, Output or CombinedOutput leaves a Debug line with its
// arguments, exit status and duration.
type gitCmd struct {
	*exec.Cmd
	ctx  context.Context // for the trace line's request_id
	dir  string
	args []string // as traced: without -C and identity flags
}

func command(ctx context.Context, dir string, args ...string) *gitCmd {
	return &gitCmd{
		Cmd:  exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...),
		ctx:  ctx,
		dir:  dir,
		args: args,
	}
}

func (c *gitCmd) Run() error {
	start := time.Now()
	err := c.Cmd.Run()
	c.trace(start, err)
	return err
}

func (c *gitCmd) Output() ([]byte, error) {
	start := time.Now()
	out, err := c.Cmd.Output()
	c.trace(start, err)
	return out, err
}

func (c *gitCmd) CombinedOutput() ([]byte, error) {
	start := time.Now()
	out, err := c.Cmd.CombinedOutput()
	c.trace(start, err)
	return out, err
}

func (c *gitCmd) trace(start time.Time, err error) {
	l := pkgLog.Load()
	if l == nil || !l.Enabled(c.ctx, slog.LevelDebug) {
		return
	}
	// -1 when git never ran (missing binary, cancelled before start).
	attrs := []any{"dir", c.dir, "args", clipArgs(c.args),
		"exit", c.ProcessState.ExitCode(), "dur_ms", time.Since(start).Milliseconds()}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	l.DebugContext(c.ctx, "git", attrs...)
}
