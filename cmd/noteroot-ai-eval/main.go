// Command noteroot-ai-eval runs the maintainer's gold set against a running
// noteroot-ai sidecar and prints recall@5, MRR and citation coverage (design
// docs/design/ai-assistant.md section 16, docs/ai-eval.md).
//
// Exit codes: 0 pass, 1 a gate failed (a regression, low coverage, an outage,
// more than 20 percent failed questions, an interrupted run), 2 bad usage or an input could not be
// read or written. The gold set, the baseline and the review sheet are private
// and belong outside the repository.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"noteroot/internal/ai/eval"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("noteroot-ai-eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	goldPath := fs.String("gold", "", "gold-set file, one JSON object per line (required)")
	url := fs.String("url", "http://127.0.0.1:8787", "base URL of the running noteroot-ai sidecar")
	slug := fs.String("slug", "", "notebook slug (required)")
	secretEnv := fs.String("secret-env", "AI_PROXY_SECRET", "environment variable holding the sidecar shared secret")
	baseline := fs.String("baseline", "", "baseline file to compare with; recall@5 may fall at most 5 points")
	writeBaseline := fs.String("write-baseline", "", "write this run's numbers as the baseline file")
	note := fs.String("note", "", "free text stored in the baseline (embedder, model, prompt version)")
	sheet := fs.String("review-sheet", "", "write a 20-answer faithfulness review sheet here (private: holds answer text)")
	seed := fs.Uint64("seed", 1, "seed for the faithfulness sample")
	allowInsecure := fs.Bool("allow-insecure", false, "allow plain http to a non-loopback -url (the secret travels in clear)")
	retrievalOnly := fs.Bool("retrieval-only", false, "no provider configured: do not gate citation coverage")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "noteroot-ai-eval: "+format+"\n", a...)
		return 2
	}
	if *goldPath == "" || *slug == "" {
		return fail("-gold and -slug are required")
	}
	if err := eval.CheckURL(*url, *allowInsecure); err != nil {
		return fail("%v", err)
	}
	secret := getenv(*secretEnv)
	if secret == "" {
		return fail("the sidecar secret is not set in $%s", *secretEnv)
	}
	if eval.InsideRepo(*goldPath) {
		fmt.Fprintf(stderr, "warning: %s is inside a git work tree; the gold set holds private questions, keep it outside the repository\n", *goldPath)
	}
	if *sheet != "" && eval.InsideRepo(*sheet) {
		return fail("the review sheet holds answer text and must not be inside a git work tree: %s", *sheet)
	}
	qs, err := eval.Load(*goldPath)
	if err != nil {
		return fail("%v", err)
	}
	var base *eval.Baseline
	if *baseline != "" {
		if base, err = eval.ReadBaseline(*baseline); err != nil {
			return fail("%v", err)
		}
		if err := base.CheckGold(eval.Summary{Questions: len(qs), GoldHash: eval.GoldHash(qs)}); err != nil {
			return fail("%s: %v", *baseline, err)
		}
	}

	rep := eval.Run(ctx, &eval.HTTPAsker{BaseURL: *url, Secret: secret, Slug: *slug}, qs)

	if *sheet != "" {
		if err := eval.WriteSheet(*sheet, eval.Sample(rep.Results, eval.SampleSize, *seed), *seed); err != nil {
			return fail("%v", err)
		}
	}
	failures := eval.Gate(rep.Summary, base, eval.GateOptions{RetrievalOnly: *retrievalOnly})
	if ctx.Err() != nil {
		failures = append(failures, "the run was interrupted")
	}
	fmt.Fprint(stdout, eval.Format(rep, base, failures))
	if *writeBaseline != "" && len(failures) == 0 {
		if err := eval.WriteBaseline(*writeBaseline, rep.Summary, *note); err != nil {
			return fail("%v", err)
		}
	}
	if *writeBaseline != "" && len(failures) > 0 {
		fmt.Fprintln(stderr, "noteroot-ai-eval: the run did not pass; the baseline was not written")
	}
	if len(failures) > 0 {
		return 1
	}
	return 0
}
