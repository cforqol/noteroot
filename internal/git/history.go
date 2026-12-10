package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// isolated pins git to dir's own repository. Without a ceiling, a vault
// whose .git has been removed would silently resolve to a repository in a
// parent directory (the data dir, a home dir) and operate on that instead.
func (c *gitCmd) isolated() *gitCmd {
	c.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(filepath.Clean(c.dir)))
	return c
}

// HeadSubject returns the subject line of HEAD and whether the repo has
// any commit at all.
func HeadSubject(ctx context.Context, dir string) (string, bool) {
	ctx, cancel := bounded(ctx, commandTimeout)
	defer cancel()
	out, err := command(ctx, dir, "log", "-1", "--format=%s").isolated().Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// CommitAll stages everything in dir and commits it with msg, even when
// the tree is empty. Identity travels on the command line like the
// autocommit, so no git configuration is required.
func CommitAll(ctx context.Context, dir, msg string) error {
	ctx, cancel := bounded(ctx, commandTimeout)
	defer cancel()
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=noteroot", "-c", "user.email=noteroot@local", "commit", "-q", "--allow-empty", "-m", msg},
	} {
		c := command(ctx, dir, args...).isolated()
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w\n%s", commandName(args), err, out)
		}
	}
	return nil
}

// commandName is the git subcommand in args, skipping -c options.
func commandName(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}
