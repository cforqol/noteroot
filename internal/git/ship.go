package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ErrHistoryExists is returned by UnbundleChain when the repo already has
// commits: a restore never replaces local history.
var ErrHistoryExists = errors.New("git history exists")

// importRef is where a bundle's HEAD is staged while a chain is applied.
const importRef = "refs/import/head"

// Head returns the commit HEAD points at and the branch's short name.
// ErrNoHistory means the repo has no commit yet.
func Head(ctx context.Context, dir string) (head, branch string, err error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	out, err := command(ctx, dir, "rev-parse", "--verify", "-q", "HEAD").Output()
	if err != nil {
		var ee interface{ ExitCode() int }
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "", "", ErrNoHistory
		}
		return "", "", fmt.Errorf("git rev-parse: %w", err)
	}
	head = strings.TrimSpace(string(out))
	out, err = command(ctx, dir, "symbolic-ref", "--short", "-q", "HEAD").Output()
	if err != nil {
		return "", "", fmt.Errorf("git symbolic-ref: %w", err)
	}
	return head, strings.TrimSpace(string(out)), nil
}

// IsAncestor reports whether ancestor is reachable from descendant (a commit
// is its own ancestor). A commit the repo does not know is not an ancestor.
func IsAncestor(ctx context.Context, dir, ancestor, descendant string) bool {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return command(ctx, dir, "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}

// BundleRange writes a bundle of HEAD to w: every commit when base is empty,
// otherwise only the commits after base, which a reader needs as a
// prerequisite. ErrNoHistory means the repo has no commit.
func BundleRange(ctx context.Context, dir, base string, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	args := []string{"bundle", "create", "-", "HEAD"}
	if base != "" {
		args = append(args, "^"+base)
	}
	cmd := command(ctx, dir, args...)
	cmd.Stdout = w
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(stderr.String(), "Refusing to create empty bundle") ||
			strings.Contains(stderr.String(), "nothing to bundle") ||
			strings.Contains(stderr.String(), "ambiguous argument 'HEAD'") {
			return ErrNoHistory
		}
		return fmt.Errorf("git bundle: %w\n%s", err, stderr.String())
	}
	return nil
}

// UnbundleChain applies bundles in order to a repo that has no commit yet
// and leaves HEAD on branch at the last bundle's head. A bundle whose
// prerequisites are missing fails the whole chain and leaves no HEAD, so
// a half restore is never mistaken for history. Local history is never
// replaced (ErrHistoryExists).
func UnbundleChain(ctx context.Context, dir, branch string, paths []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if command(ctx, dir, "rev-parse", "--verify", "-q", "HEAD").Run() == nil {
		return ErrHistoryExists
	}
	// The name comes from the object store: it must be a plain branch name.
	if strings.HasPrefix(branch, "-") || gitRun(ctx, dir, "check-ref-format", "refs/heads/"+branch) != nil {
		return errors.New("invalid branch name")
	}
	defer func() { _ = gitRun(context.WithoutCancel(ctx), dir, "update-ref", "-d", importRef) }()
	for _, p := range paths {
		// No automatic gc after the fetch: it would detach and keep writing in the
		// repository after this call returned (a restore must be finished when it says so).
		if err := gitRun(ctx, dir, "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "fetch.fsckObjects=true", "fetch", "-q", p, "+HEAD:"+importRef); err != nil {
			return fmt.Errorf("git fetch bundle: %w", err)
		}
	}
	if err := gitRun(ctx, dir, "update-ref", "refs/heads/"+branch, importRef); err != nil {
		return err
	}
	if err := gitRun(ctx, dir, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return err
	}
	// The index follows HEAD; the working files are the caller's.
	return gitRun(ctx, dir, "reset", "-q")
}
