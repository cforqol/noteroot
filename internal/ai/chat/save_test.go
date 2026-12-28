package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/nrstub"
	"noteroot/internal/ai/save"
	"noteroot/internal/ai/store"
	"noteroot/internal/frontmatter"
)

const saveQ = "How are leaders elected?"

func storeRun(id string, qlen int, status, answer string) store.Run {
	return store.Run{ID: id, CreatedAt: 1, QuestionLen: qlen, Status: status, Retrieved: "[]", Answer: answer}
}

type saveRig struct {
	*rig
	stub *nrstub.Stub
	nr   *nrclient.Client
}

func newSaveRig(t *testing.T, mutate func(*Options)) *saveRig {
	t.Helper()
	stub := nrstub.New(t, "work", "tok-SECRET")
	nr, err := nrclient.New(stub.URL(), "tok-SECRET", 0)
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, func(o *Options) {
		o.Notes = nr
		if mutate != nil {
			mutate(o)
		}
	})
	g.idx.st = g.st
	return &saveRig{rig: g, stub: stub, nr: nr}
}

// ask runs a question to completion and returns its run id.
func (g *saveRig) ask(q string) string {
	g.t.Helper()
	evs, err := g.run(q)
	if err != nil {
		g.t.Fatal(err)
	}
	return evs.last().Data.(DoneData).RunID
}

func (g *saveRig) read(path string) frontmatter.Doc {
	g.t.Helper()
	raw, err := g.nr.Raw(context.Background(), "work", path, "", 1<<20)
	if err != nil {
		g.t.Fatalf("read %s: %v", path, err)
	}
	return frontmatter.Parse(raw.Body)
}

func TestSave_writesAGroundedNoteUnderAI(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if err != nil {
		t.Fatal(err)
	}
	if want := save.Path(g.now, saveQ, id, 1); res.Path != want || !res.Created || res.Confidence != "grounded" || res.Content != "" {
		t.Fatalf("result = %+v, want path %s created grounded without content", res, want)
	}
	if err := save.ValidatePath(res.Path); err != nil {
		t.Fatal(err)
	}
	doc := g.read(res.Path)
	if doc.Err != nil {
		t.Fatal(doc.Err)
	}
	for k, want := range map[string]string{"source": "ai", "run_id": id, "model": "m1", "confidence": "grounded", "question": saveQ} {
		if doc.Meta[k] != want {
			t.Errorf("%s = %v, want %q", k, doc.Meta[k], want)
		}
	}
	if rf, _ := doc.Meta["retrieved_from"].([]any); len(rf) != 2 {
		t.Errorf("retrieved_from = %v", doc.Meta["retrieved_from"])
	}
	if !strings.Contains(string(doc.Body), "Leaders win (a/raft.md:3-9).") {
		t.Errorf("body = %q", doc.Body)
	}
	if g.stub.Calls("put") != 1 {
		t.Errorf("puts = %d", g.stub.Calls("put"))
	}
	logs := g.logs.String()
	if !strings.Contains(logs, id) || !strings.Contains(logs, "grounded") {
		t.Error("the save is not logged with run id and confidence")
	}
	if strings.Contains(logs, "Leaders win") || strings.Contains(logs, saveQ) {
		t.Error("the log carries question or answer text")
	}
	// The default path holds a slug of the question: it is not logged either.
	if strings.Contains(logs, res.Path) || strings.Contains(logs, "how-are-leaders") {
		t.Error("the log carries the path, which holds a slug of the question")
	}
}

func TestSave_failureAndCollisionLogsCarryNoPath(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	path := save.Path(g.now, saveQ, id, 1)
	g.stub.Put(path, "---\nrun_id: other\n---\nx\n")
	if _, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ}); !errors.Is(err, ErrPathExists) {
		t.Fatalf("err = %v, want ErrPathExists", err)
	}
	g.stub.FailNextPuts(3, 500)
	if _, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Path: "ai/my-private-name.md"}); !errors.Is(err, ErrWriteFailed) {
		t.Fatalf("err = %v, want ErrWriteFailed", err)
	}
	logs := g.logs.String()
	if logs == "" || strings.Contains(logs, "how-are-leaders") || strings.Contains(logs, "my-private-name") {
		t.Errorf("logs empty or carry a path: %q", logs)
	}
}

func TestSave_previewWritesNothing(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Preview: true})
	if err != nil || res.Created || !strings.HasPrefix(res.Content, "---\n") || res.Path == "" || res.Confidence != "grounded" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if g.stub.Calls("put") != 0 {
		t.Error("a preview must not write")
	}
}

func TestSave_aSecondSaveOfTheSameRunIsIdempotent(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	first, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if err != nil {
		t.Fatal(err)
	}
	second, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if err != nil || second.Created || second.Path != first.Path {
		t.Fatalf("second = %+v err = %v", second, err)
	}
	if g.stub.Calls("put") != 2 {
		t.Errorf("puts = %d, want 2 attempts and one file", g.stub.Calls("put"))
	}
}

func TestSave_concurrentSavesOfOneRunMakeOneNote(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	var wg sync.WaitGroup
	created := make(chan bool, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
			if err != nil {
				t.Error(err)
			}
			created <- res.Created
		}()
	}
	wg.Wait()
	close(created)
	n := 0
	for c := range created {
		if c {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d saves report Created, want exactly 1", n)
	}
}

func TestSave_aDifferentRunAtThePathIsRefused(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.stub.Put("ai/mine.md", "---\nrun_id: \"someone-else\"\n---\n\nold\n")
	_, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Path: "ai/mine.md"})
	if !errors.Is(err, ErrPathExists) {
		t.Fatalf("err = %v", err)
	}
	if g.read("ai/mine.md").Meta["run_id"] != "someone-else" {
		t.Error("the existing note was changed")
	}
	g.stub.Put("ai/plain.md", "no frontmatter\n")
	if _, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Path: "ai/plain.md"}); !errors.Is(err, ErrPathExists) {
		t.Errorf("a note without frontmatter: err = %v", err)
	}
}

func TestSave_aChosenPathIsUsedWhenValid(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Path: "ai/raft/leaders.md"})
	if err != nil || res.Path != "ai/raft/leaders.md" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestSave_badPathsAreRefusedBeforeAnyWrite(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	for _, p := range []string{"ai/../x.md", "ai//x.md", `ai\x.md`, "notes/x.md", "/ai/x.md", "ai/x.txt", "ai/X.md", "ai/%2e.md", "ai/.hid.md"} {
		_, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Path: p})
		if !errors.Is(err, ErrBadPath) {
			t.Errorf("%q: err = %v", p, err)
		}
	}
	if g.stub.Calls("put") != 0 || g.stub.Calls("raw") != 0 {
		t.Errorf("puts = %d raws = %d, want none", g.stub.Calls("put"), g.stub.Calls("raw"))
	}
}

func TestSave_retriesATransientFailureThenWrites(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.stub.FailNextPuts(2, 503)
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if err != nil || !res.Created {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if g.stub.Calls("put") != 3 {
		t.Errorf("puts = %d", g.stub.Calls("put"))
	}
}

func TestSave_aWriteThatKeepsFailingLeavesTheRunReadableAndPreviewable(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.stub.FailNextPuts(3, 503)
	_, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if !errors.Is(err, ErrWriteFailed) {
		t.Fatalf("err = %v", err)
	}
	if s, code, msg := Failure(err); s != 502 || code != "write_failed" || !strings.Contains(msg, "download the note instead") {
		t.Errorf("failure = %d %s %q", s, code, msg)
	}
	if _, ok, _ := g.st.GetRun(id); !ok {
		t.Error("the run was lost")
	}
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Preview: true})
	if err != nil || res.Content == "" {
		t.Fatalf("preview after failure: %+v %v", res, err)
	}
	if res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ}); err != nil || !res.Created {
		t.Errorf("a later save must succeed: %+v %v", res, err)
	}
}

func TestSave_writeRefusalsAreMappedAndNeverLeakTheToken(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.stub.ExpireToken()
	_, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if !errors.Is(err, ErrWriteRefused) {
		t.Fatalf("err = %v", err)
	}
	if s, code, msg := Failure(err); s != 502 || code != "write_refused" || strings.Contains(msg, "SECRET") || strings.Contains(g.logs.String(), "SECRET") {
		t.Errorf("failure = %d %s %q", s, code, msg)
	}
	g2 := newSaveRig(t, nil)
	id2 := g2.ask(saveQ)
	g2.stub.LockNotebook(true)
	_, err = g2.c.Save(context.Background(), SaveInput{RunID: id2, Question: saveQ})
	if s, code, _ := Failure(err); s != 423 || code != "locked" {
		t.Errorf("locked notebook: %d %s (%v)", s, code, err)
	}
}

func TestSave_aNoteLockedSinceTheAnswerIsNeverSaved(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.idx.drop = map[string]bool{"b.md": true}
	g.idx.purge = true
	_, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if !errors.Is(err, ErrUnknownRun) {
		t.Fatalf("err = %v", err)
	}
	if g.stub.Calls("put") != 0 {
		t.Error("text derived from a locked note was written")
	}
	if _, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Preview: true}); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("preview of a purged run: %v", err)
	}
}

func TestSave_aNoteChangedSinceTheAnswerIsDroppedAndConfidenceOnlyFalls(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.idx.drop = map[string]bool{"a/raft.md": true} // changed: not purged
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if err != nil {
		t.Fatal(err)
	}
	if res.Confidence != "speculative" {
		t.Errorf("confidence = %s", res.Confidence)
	}
	doc := g.read(res.Path)
	rf, _ := doc.Meta["retrieved_from"].([]any)
	if len(rf) != 1 || !strings.Contains(fmt.Sprint(rf[0]), "b.md") || strings.Contains(fmt.Sprint(rf), "raft") {
		t.Errorf("retrieved_from = %v", rf)
	}
}

func TestSave_anUncitedParagraphIsNotGrounded(t *testing.T) {
	g := newSaveRig(t, nil)
	g.prov.script = say("Leaders win (a/raft.md:3-9).\n", "\n", "And something I made up.\n")
	id := g.ask(saveQ)
	res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ, Preview: true})
	if err != nil || res.Confidence != "partial" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestSave_anUnreachableNoterootRefusesLikeChat(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	g.idx.revalErr = nrclient.ErrUnavailable
	_, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: saveQ})
	if s, code, _ := Failure(err); s != 503 || code != "noteroot_unavailable" {
		t.Fatalf("%d %s (%v)", s, code, err)
	}
	if g.stub.Calls("put") != 0 {
		t.Error("written although the notes could not be confirmed")
	}
}

func TestSave_refusals(t *testing.T) {
	g := newSaveRig(t, nil)
	id := g.ask(saveQ)
	nc := newSaveRig(t, func(o *Options) {
		o.Retriever = &fakeRet{}
	})
	noCtx := nc.ask(saveQ)
	if err := g.st.PutRun(storeRun("withheld", len(saveQ), "ok", ""), nil); err != nil {
		t.Fatal(err)
	}
	if err := g.st.PutRun(storeRun("failed", len(saveQ), "error", "partial text"), nil); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		g    *saveRig
		in   SaveInput
		want error
	}{
		"no writer":         {newSaveRig(t, func(o *Options) { o.Notes = nil }), SaveInput{RunID: id, Question: saveQ}, ErrSaveUnavailable},
		"bad run id":        {g, SaveInput{RunID: "a/b", Question: saveQ}, ErrUnknownRun},
		"empty run id":      {g, SaveInput{Question: saveQ}, ErrUnknownRun},
		"unknown run":       {g, SaveInput{RunID: "nope", Question: saveQ}, ErrUnknownRun},
		"withheld answer":   {g, SaveInput{RunID: "withheld", Question: saveQ}, ErrNothingToSave},
		"errored run":       {g, SaveInput{RunID: "failed", Question: saveQ}, ErrNothingToSave},
		"no context":        {nc, SaveInput{RunID: noCtx, Question: saveQ}, ErrNothingToSave},
		"empty question":    {g, SaveInput{RunID: id, Question: "  "}, ErrBadQuestion},
		"long question":     {g, SaveInput{RunID: id, Question: strings.Repeat("a", MaxQuestionBytes+1)}, ErrBadQuestion},
		"invalid utf8":      {g, SaveInput{RunID: id, Question: "a\xff"}, ErrBadQuestion},
		"another question":  {g, SaveInput{RunID: id, Question: "Something entirely different but longer"}, ErrBadQuestion},
		"same length other": {g, SaveInput{RunID: id, Question: "How are leaders elected!"}, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := tc.g.c.Save(context.Background(), tc.in)
			if tc.want == nil {
				// the length is the only thing the sidecar kept of the question
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if g.stub.Calls("put") != 1 || nc.stub.Calls("put") != 0 {
		t.Errorf("puts = %d/%d: only the same-length case may write", g.stub.Calls("put"), nc.stub.Calls("put"))
	}
}

func TestSave_questionWhitespaceAndMultibyteMatchTheStoredLength(t *testing.T) {
	g := newSaveRig(t, nil)
	q := "  Qui élit les chefs ? \n"
	id := g.ask(q)
	if _, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: q, Preview: true}); err != nil {
		t.Errorf("as asked: %v", err)
	}
	// the stored length is that of the question as asked
	if _, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: "Qui élit ?", Preview: true}); !errors.Is(err, ErrBadQuestion) {
		t.Errorf("another question: %v", err)
	}
}

func TestSave_twentyRunsMakeTwentyDistinctNotesUnderAI(t *testing.T) {
	g := newSaveRig(t, nil)
	seen := map[string]bool{}
	for i := range 20 {
		q := fmt.Sprintf("Question number %d about leaders?", i)
		id := g.ask(q)
		res, err := g.c.Save(context.Background(), SaveInput{RunID: id, Question: q})
		if err != nil || !res.Created {
			t.Fatalf("%d: %+v %v", i, res, err)
		}
		if err := save.ValidatePath(res.Path); err != nil || !strings.HasPrefix(res.Path, "ai/") || seen[res.Path] {
			t.Fatalf("%d: path %q (%v) invalid or reused", i, res.Path, err)
		}
		seen[res.Path] = true
	}
	if g.stub.Calls("put") != 20 {
		t.Errorf("puts = %d", g.stub.Calls("put"))
	}
}

func TestFailure_saveErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{ErrSaveUnavailable, 503, "save_unavailable"},
		{ErrNothingToSave, 409, "nothing_to_save"},
		{ErrBadPath, 400, "bad_path"},
		{ErrPathExists, 409, "path_exists"},
		{ErrWriteRefused, 502, "write_refused"},
		{ErrWriteFailed, 502, "write_failed"},
		{fmt.Errorf("x: %w", ErrBadPath), 400, "bad_path"},
	}
	for _, tc := range cases {
		s, code, msg := Failure(tc.err)
		if s != tc.status || code != tc.code || msg == "" {
			t.Errorf("%v: %d %s %q", tc.err, s, code, msg)
		}
	}
	if _, _, msg := Failure(ErrPathExists); !strings.Contains(msg, "another") {
		t.Errorf("path_exists must tell the user to choose another name: %q", msg)
	}
}
