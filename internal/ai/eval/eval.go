// Package eval is the gold-set evaluation harness for the AI sidecar (design
// docs/design/ai-assistant.md section 16, #242). It asks a sidecar the
// maintainer's own questions, scores retrieval (recall@5, MRR) and grounding
// (citation coverage), samples answers for a manual faithfulness check and
// compares the run with a stored baseline.
//
// The gold set, the baseline and the review sheet are private: the first holds
// the maintainer's questions, the last holds answer text. They live outside
// the repository; nothing here ships vault content.
package eval

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Gate values (design section 16). The absolute recall gate is deliberately
// absent: it is set from the first real baseline, see docs/ai-eval.md.
const (
	RecallDropLimit  = 0.05 // a drop of more than 5 points against the baseline blocks the change
	CoverageMin      = 0.90
	RecallK          = 5
	SampleSize       = 20
	maxQuestionBytes = 4096
	MaxFailedShare   = 0.20 // more than this share of failed questions blocks the change
	maxNoteRunes     = 200
	maxErrShown      = 5
	maxErrRunes      = 120
)

// Question is one gold-set line.
type Question struct {
	Question string   `json:"question"`
	Expected []string `json:"expected_paths"`
	MustCite []string `json:"answer_must_cite,omitempty"`
}

func validPath(p string) bool {
	return p != "" && !strings.ContainsAny(p, "\\\x00") && !path.IsAbs(p) && path.Clean(p) == p && p != "." && !slices.Contains(strings.Split(p, "/"), "..")
}

// Parse reads a gold set: one JSON object per line, blank lines skipped. Every
// line is validated; the error names the line.
func Parse(r io.Reader) ([]Question, error) {
	var out []Question
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var q Question
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&q); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if dec.More() {
			return nil, fmt.Errorf("line %d: more than one JSON value", n)
		}
		q.Question = strings.TrimSpace(q.Question)
		switch {
		case q.Question == "" || len(q.Question) > maxQuestionBytes:
			return nil, fmt.Errorf("line %d: question must be 1 to %d bytes", n, maxQuestionBytes)
		case seen[q.Question]:
			return nil, fmt.Errorf("line %d: duplicate question", n)
		case len(q.Expected) == 0:
			return nil, fmt.Errorf("line %d: expected_paths needs at least one note path", n)
		}
		for _, p := range append(append([]string{}, q.Expected...), q.MustCite...) {
			if !validPath(p) {
				return nil, fmt.Errorf("line %d: %q is not a clean relative note path", n, p)
			}
		}
		seen[q.Question] = true
		out = append(out, q)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("the gold set has no questions")
	}
	return out, nil
}

// Load reads and validates a gold-set file.
func Load(file string) ([]Question, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	qs, err := Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return qs, nil
}

// Answer is what a sidecar returned for one question.
type Answer struct {
	Retrieved []string // note paths in rank order, as the retrieval event lists them
	Text      string   // the streamed answer; empty when no provider is configured
}

// Asker asks one question. HTTPAsker is the production one; tests inject a fake.
type Asker interface {
	Ask(ctx context.Context, question string) (Answer, error)
}

func distinct(paths []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// RecallAt is the share of expected notes among the first k distinct retrieved notes.
func RecallAt(k int, expected, retrieved []string) float64 {
	if len(expected) == 0 {
		return 0
	}
	top := distinct(retrieved)
	if len(top) > k {
		top = top[:k]
	}
	in := map[string]bool{}
	for _, p := range top {
		in[p] = true
	}
	hit := 0
	for _, p := range distinct(expected) {
		if in[p] {
			hit++
		}
	}
	return float64(hit) / float64(len(distinct(expected)))
}

// ReciprocalRank is 1/rank of the first expected note among the distinct
// retrieved notes, or 0 when none was retrieved.
func ReciprocalRank(expected, retrieved []string) float64 {
	want := map[string]bool{}
	for _, p := range expected {
		want[p] = true
	}
	for i, p := range distinct(retrieved) {
		if want[p] {
			return 1 / float64(i+1)
		}
	}
	return 0
}

// citeRe is the citation form the system prompt asks for: (path.md:40-88).
var citeRe = regexp.MustCompile(`\(([^():\n]+\.md):\d{1,18}(?:-\d{1,18})?\)`)

func citedPaths(text string, retrieved []string) map[string]bool {
	known := map[string]bool{}
	for _, p := range retrieved {
		known[p] = true
	}
	out := map[string]bool{}
	for _, m := range citeRe.FindAllStringSubmatch(text, -1) {
		if known[m[1]] {
			out[m[1]] = true
		}
	}
	return out
}

func paragraphs(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var out []string
	for _, p := range regexp.MustCompile(`\n[ \t]*\n`).Split(text, -1) {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

// Coverage is the share of answer paragraphs with at least one citation of a
// retrieved note, and the paragraph count.
func Coverage(text string, retrieved []string) (float64, int) {
	ps := paragraphs(text)
	if len(ps) == 0 {
		return 0, 0
	}
	ok := 0
	for _, p := range ps {
		if len(citedPaths(p, retrieved)) > 0 {
			ok++
		}
	}
	return float64(ok) / float64(len(ps)), len(ps)
}

// Result is the score of one question. Err is set when the sidecar failed; the
// question then scores zero retrieval and no grounding.
type Result struct {
	Question   string
	Expected   []string
	Retrieved  []string
	Text       string
	Answered   bool
	Recall5    float64
	RR         float64
	Paragraphs int
	Covered    int
	MustCiteOK bool
	Err        string
}

// Summary is the run in four numbers.
type Summary struct {
	Questions      int
	Answered       int
	Recall5        float64
	MRR            float64
	Coverage       float64 // pooled over the paragraphs of all answers
	MustCiteFailed int     // answered questions that missed an answer_must_cite note
	Failed         int     // questions the sidecar could not answer at all
	GoldHash       string  // identifies the question list, see GoldHash
}

// GoldHash identifies a gold set by its questions (order does not matter), so
// a baseline from another set is recognised.
func GoldHash(qs []Question) string {
	names := make([]string, len(qs))
	for i, q := range qs {
		names[i] = q.Question
	}
	slices.Sort(names)
	sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
	return hex.EncodeToString(sum[:])
}

// CoverageMeasured is false when no question produced answer text (no provider).
func (s Summary) CoverageMeasured() bool { return s.Answered > 0 }

// Report is a whole run.
type Report struct {
	Results []Result
	Summary Summary
	Failed  int // questions the sidecar could not answer at all
}

// Run asks every question in order and scores it. One failing question does
// not stop the run; a cancelled context records the rest as failed.
func Run(ctx context.Context, a Asker, qs []Question) Report {
	var rep Report
	var sumR, sumRR float64
	var paras, covered int
	for _, q := range qs {
		r := Result{Question: q.Question, Expected: q.Expected, MustCiteOK: true}
		var ans Answer
		err := ctx.Err()
		if err == nil {
			ans, err = a.Ask(ctx, q.Question)
		}
		if err != nil {
			r.Err = err.Error()
			rep.Failed++
		} else {
			r.Retrieved = distinct(ans.Retrieved)
			r.Text = ans.Text
			r.Recall5 = RecallAt(RecallK, q.Expected, r.Retrieved)
			r.RR = ReciprocalRank(q.Expected, r.Retrieved)
			if strings.TrimSpace(ans.Text) != "" {
				r.Answered = true
				c, n := Coverage(ans.Text, r.Retrieved)
				r.Paragraphs, r.Covered = n, int(c*float64(n)+0.5)
				cited := citedPaths(ans.Text, r.Retrieved)
				for _, p := range q.MustCite {
					if !cited[p] {
						r.MustCiteOK = false
					}
				}
			}
		}
		if r.Answered {
			rep.Summary.Answered++
			paras += r.Paragraphs
			covered += r.Covered
			if !r.MustCiteOK {
				rep.Summary.MustCiteFailed++
			}
		}
		sumR += r.Recall5
		sumRR += r.RR
		rep.Results = append(rep.Results, r)
	}
	s := &rep.Summary
	s.Questions, s.Failed, s.GoldHash = len(qs), rep.Failed, GoldHash(qs)
	if len(qs) > 0 {
		s.Recall5, s.MRR = sumR/float64(len(qs)), sumRR/float64(len(qs))
	}
	if paras > 0 {
		s.Coverage = float64(covered) / float64(paras)
	}
	return rep
}

// Sample picks up to n answered results at random, reproducibly for a seed.
func Sample(rs []Result, n int, seed uint64) []Result {
	var pool []Result
	for _, r := range rs {
		if r.Answered {
			pool = append(pool, r)
		}
	}
	if len(pool) == 0 {
		return nil
	}
	rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)).Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	if len(pool) > n {
		pool = pool[:n]
	}
	return pool
}

// Clean strips what a terminal or a markdown reader would act on: C0/C1
// controls (ESC, OSC, CR...), DEL, bidi controls and invalid UTF-8. Newline
// and tab survive only when keepLayout is set; otherwise they become a space.
func Clean(s string, keepLayout bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			if keepLayout {
				return r
			}
			return ' '
		case r == utf8.RuneError, unicode.IsControl(r),
			r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069,
			r == 0x200E, r == 0x200F, r == 0x061C, r == 0x2028, r == 0x2029:
			return -1
		}
		return r
	}, s)
}

// fence wraps text in a code fence longer than any backtick run inside it.
func fence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", max(3, longest+1))
	return f + "\n" + strings.TrimRight(text, "\n") + "\n" + f
}

// writePrivate writes file with mode 0600. It refuses an existing symlink and
// replaces the file through a fresh 0600 temporary file, so an old looser mode
// is not kept and no link is followed.
func writePrivate(file string, data []byte) error {
	if fi, err := os.Lstat(file); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to write through it", file)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o600)
	}
	if err == nil {
		err = os.Rename(name, file)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// WriteSheet writes the faithfulness review sheet (0600). It holds question and
// answer text: keep it private. Text is stripped of control characters and the
// answer sits in a code fence; the checkboxes are only ever written here.
func WriteSheet(file string, items []Result, seed uint64) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# Faithfulness spot check (seed %d, %d answers)\n\n", seed, len(items))
	b.WriteString("This sheet holds private questions and answer text. Keep it out of the repository and delete it after the review.\n\n")
	b.WriteString("For each answer mark one box: every claim is supported by the cited note, or it is not.\n\n")
	for i, r := range items {
		paths := make([]string, len(r.Retrieved))
		for j, p := range r.Retrieved {
			paths[j] = Clean(p, false)
		}
		fmt.Fprintf(&b, "## %d. %s\n\nRetrieved: %s\n\n%s\n\n- [ ] supported by the cited note\n- [ ] not supported\n\n",
			i+1, Clean(r.Question, false), strings.Join(paths, ", "), fence(Clean(r.Text, true)))
	}
	return writePrivate(file, []byte(b.String()))
}

// InsideRepo reports whether file lies in a git work tree (a .git directory or
// file in a parent, symlinks resolved), so a caller can warn about private files.
func InsideRepo(file string) bool {
	abs, err := filepath.Abs(file)
	if err != nil {
		return false
	}
	dir := filepath.Dir(abs)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	for ; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// Baseline is the stored reference run.
type Baseline struct {
	Recall5   float64 `json:"recall5"`
	MRR       float64 `json:"mrr"`
	Coverage  float64 `json:"coverage"`
	Questions int     `json:"questions"`
	Answered  int     `json:"answered"`
	Note      string  `json:"note,omitempty"` // free text: embedder, prompt version
	GoldHash  string  `json:"gold_hash"`
}

// CheckGold reports why the baseline was not taken on this run's gold set.
func (b *Baseline) CheckGold(s Summary) error {
	if b.Questions != s.Questions || b.GoldHash != s.GoldHash {
		return fmt.Errorf("the baseline was taken on a different gold set (%d questions, this run %d); write a new baseline", b.Questions, s.Questions)
	}
	return nil
}

// WriteBaseline stores the run's numbers (0600). The note is cleaned and cut to
// 200 characters.
func WriteBaseline(file string, s Summary, note string) error {
	r := []rune(Clean(note, false))
	if len(r) > maxNoteRunes {
		r = r[:maxNoteRunes]
	}
	note = string(r)
	b, err := json.MarshalIndent(Baseline{Recall5: s.Recall5, MRR: s.MRR, Coverage: s.Coverage, Questions: s.Questions, Answered: s.Answered, GoldHash: s.GoldHash, Note: note}, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(file, append(b, '\n'))
}

// ReadBaseline loads and range-checks a baseline.
func ReadBaseline(file string) (*Baseline, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	for _, v := range []float64{b.Recall5, b.MRR, b.Coverage} {
		if v < 0 || v > 1 {
			return nil, fmt.Errorf("%s: metrics must be between 0 and 1", file)
		}
	}
	return &b, nil
}

// GateOptions tune Gate.
type GateOptions struct {
	RetrievalOnly bool // no provider configured: coverage is not gated
}

// Gate returns the reasons the run must block the change; none means pass.
// There is no absolute recall gate: until a baseline exists only coverage
// applies. Once one exists, recall may fall by at most RecallDropLimit.
func Gate(s Summary, base *Baseline, o GateOptions) []string {
	if s.Questions == 0 {
		return []string{"the gold set is empty"}
	}
	var out []string
	switch {
	case s.Failed >= s.Questions:
		out = append(out, "every question failed: the sidecar was unreachable or refused the requests")
	case float64(s.Failed) > MaxFailedShare*float64(s.Questions)+1e-9:
		out = append(out, fmt.Sprintf("%d of %d questions failed, more than %.0f%%", s.Failed, s.Questions, MaxFailedShare*100))
	}
	if base != nil && base.Recall5-s.Recall5 > RecallDropLimit+1e-9 {
		out = append(out, fmt.Sprintf("recall@5 fell %.1f points (%.3f vs baseline %.3f), the limit is %.0f",
			(base.Recall5-s.Recall5)*100, s.Recall5, base.Recall5, RecallDropLimit*100))
	}
	if !o.RetrievalOnly {
		switch {
		case !s.CoverageMeasured():
			out = append(out, "citation coverage not measured: no question produced an answer (configure a provider or pass -retrieval-only)")
		case s.Coverage < CoverageMin-1e-9:
			out = append(out, fmt.Sprintf("citation coverage %.3f is below %.2f", s.Coverage, CoverageMin))
		}
	}
	return out
}

// Format renders the small report table.
func Format(rep Report, base *Baseline, failures []string) string {
	s := rep.Summary
	var b strings.Builder
	row := func(name string, v float64, bv *float64, ok bool) {
		val := "n/a"
		if ok {
			val = fmt.Sprintf("%.3f", v)
		}
		bs, ds := "-", "-"
		if bv != nil {
			bs = fmt.Sprintf("%.3f", *bv)
			if ok {
				ds = fmt.Sprintf("%+.3f", v-*bv)
			}
		}
		fmt.Fprintf(&b, "%-20s %8s %10s %8s\n", name, val, bs, ds)
	}
	fmt.Fprintf(&b, "%-20s %8s %10s %8s\n", "metric", "value", "baseline", "delta")
	var br, bm, bc *float64
	if base != nil {
		br, bm, bc = &base.Recall5, &base.MRR, &base.Coverage
	}
	row("recall@5", s.Recall5, br, true)
	row("mrr", s.MRR, bm, true)
	row("citation coverage", s.Coverage, bc, s.CoverageMeasured())
	fmt.Fprintf(&b, "\nquestions %d, answered %d, failed %d, must-cite misses %d\n", s.Questions, s.Answered, rep.Failed, s.MustCiteFailed)
	shown := 0
	for i, r := range rep.Results {
		if r.Err == "" || shown == maxErrShown {
			continue
		}
		shown++
		msg := []rune(Clean(r.Err, false))
		if len(msg) > maxErrRunes {
			msg = append(msg[:maxErrRunes], '…')
		}
		fmt.Fprintf(&b, "  question %d failed: %s\n", i+1, string(msg))
	}
	if len(failures) == 0 {
		b.WriteString("PASS\n")
		return b.String()
	}
	b.WriteString("FAIL\n")
	for _, f := range failures {
		fmt.Fprintf(&b, "  - %s\n", f)
	}
	return b.String()
}
