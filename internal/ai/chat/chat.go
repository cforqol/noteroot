// Package chat is the sidecar's question-answering backend (design 7, 8.5,
// 11, 13, 14). Start accepts a question after every cheap refusal (no
// provider, no opt-in, a locked notebook, the per-day and per-month caps) and
// returns a run id; Claim and Stream then run it: retrieve with every chunk
// revalidated against noteroot, assemble the prompt, stream the provider's
// answer through a sanitizer, keep only citations of retrieved notes that
// still exist, and write the audit and cost rows.
//
// The model has no tools and chat has no write path: nothing here can create,
// change or delete a note. Logs carry ids, lengths, counts and costs, never a
// question, a chunk or a key.
package chat

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"noteroot/internal/ai/chunker"
	"noteroot/internal/ai/config"
	"noteroot/internal/ai/indexer"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/prompt"
	"noteroot/internal/ai/provider"
	"noteroot/internal/ai/retrieve"
	"noteroot/internal/ai/store"
)

// Errors of Start and Claim, matched with errors.Is.
var (
	ErrBadQuestion        = errors.New("question must be 1 to 4000 bytes of text")
	ErrNoProvider         = provider.ErrNotConfigured
	ErrProviderNotAllowed = errors.New("this notebook has not opted in to a cloud provider (allow_provider)")
	ErrDailyCap           = errors.New("the per-day run cap is reached")
	ErrMonthlyCap         = errors.New("the per-month spend cap is reached")
	ErrBusy               = errors.New("too many runs are waiting to start")
	ErrUnknownRun         = errors.New("unknown, expired or already started run")
)

const (
	// MaxQuestionBytes bounds a question.
	MaxQuestionBytes = 4000
	maxHeadingRunes  = 200
	maxWaiting       = 64
	pendingTTL       = 2 * time.Minute
	runTimeout       = 5 * time.Minute

	noContext = "No notes in this notebook matched the question."
)

// Retriever is retrieve.Retriever.
type Retriever interface {
	Retrieve(ctx context.Context, req retrieve.Request) (retrieve.Result, error)
}

// Index is the part of the indexer chat needs.
type Index interface {
	Ready() error
	Revalidate(ctx context.Context, chunks []store.Chunk) ([]store.Chunk, error)
}

// Options configure a Chat (one per notebook).
type Options struct {
	Slug      string
	Retriever Retriever
	Index     Index
	Store     *store.Store
	Notes     NoteWriter // optional: without it Save is unavailable

	Provider        provider.Provider
	ProviderCfg     *config.Provider // prices
	ProviderAllowed bool             // config.ProviderAllowed(slug)

	MaxInputTokens  int     // default 8000
	MaxOutputTokens int     // default 2000
	DailyRuns       int     // 0 disables the cap
	MonthlyUSD      float64 // 0 disables the cap
	MaxConcurrent   int     // runs streaming at once, default 4

	Now func() time.Time
	Log *slog.Logger
}

// Input is a question.
type Input struct {
	Question      string
	AnchorPath    string
	AnchorHeading string
}

// Event is one SSE event; Data is JSON-encoded by the server.
type Event struct {
	Name string
	Data any
}

// Event payloads.
type (
	Source struct {
		Path      string `json:"path"`
		LineStart int    `json:"line_start"`
		LineEnd   int    `json:"line_end"`
	}
	RetrievalData struct {
		Chunks   []Source `json:"chunks"`
		Degraded bool     `json:"degraded"`
	}
	TokenData struct {
		Text string `json:"text"`
	}
	CitationData struct {
		Path string `json:"path"`
		From int    `json:"from"`
		To   int    `json:"to"`
	}
	UsageData struct {
		TokensIn  int     `json:"tokens_in"`
		TokensOut int     `json:"tokens_out"`
		USD       float64 `json:"usd"`
	}
	DoneData struct {
		RunID  string `json:"run_id"`
		Status string `json:"status"`
	}
	ErrorData struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
)

// RunInfo is a row of GET /runs. The answer text stays in the database.
type RunInfo struct {
	RunID       string          `json:"run_id"`
	CreatedAt   int64           `json:"created_at"`
	QuestionLen int             `json:"question_len"`
	Status      string          `json:"status"`
	Retrieved   json.RawMessage `json:"retrieved"`
}

type waiting struct {
	in Input
	at time.Time
}

// Chat serves one notebook.
type Chat struct {
	o       Options
	mu      sync.Mutex
	pending map[string]waiting
	running int

	smu    sync.Mutex
	saving map[string]*saveLock
}

// New builds a Chat.
func New(o Options) *Chat {
	if o.MaxInputTokens <= 0 {
		o.MaxInputTokens = 8000
	}
	if o.MaxOutputTokens <= 0 {
		o.MaxOutputTokens = 2000
	}
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = 4
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Chat{o: o, pending: map[string]waiting{}, saving: map[string]*saveLock{}}
}

// Failure maps an error to the HTTP status, the stable machine code and a
// message that is safe to show: it never carries note text or a key.
func Failure(err error) (status int, code, msg string) {
	switch {
	case errors.Is(err, ErrBadQuestion):
		return 400, "bad_request", ErrBadQuestion.Error()
	case errors.Is(err, ErrNoProvider):
		return 503, "no_provider", "no provider configured"
	case errors.Is(err, ErrProviderNotAllowed):
		return 403, "provider_not_allowed", ErrProviderNotAllowed.Error()
	case errors.Is(err, ErrDailyCap):
		return 429, "daily_cap", ErrDailyCap.Error()
	case errors.Is(err, ErrMonthlyCap):
		return 429, "monthly_cap", ErrMonthlyCap.Error()
	case errors.Is(err, ErrBusy):
		return 429, "busy", ErrBusy.Error()
	case errors.Is(err, ErrUnknownRun):
		return 404, "unknown_run", ErrUnknownRun.Error()
	case errors.Is(err, ErrSaveUnavailable):
		return 503, "save_unavailable", ErrSaveUnavailable.Error()
	case errors.Is(err, ErrNothingToSave):
		return 409, "nothing_to_save", ErrNothingToSave.Error()
	case errors.Is(err, ErrBadPath):
		return 400, "bad_path", ErrBadPath.Error()
	case errors.Is(err, ErrPathExists):
		return 409, "path_exists", ErrPathExists.Error()
	case errors.Is(err, ErrWriteRefused):
		return 502, "write_refused", "noteroot refused to store the note (token scope, encryption or request); download the note instead"
	case errors.Is(err, ErrWriteFailed):
		return 502, "write_failed", ErrWriteFailed.Error()
	case errors.Is(err, indexer.ErrNotebookLocked), nrclient.IsLock(err), errors.Is(err, nrclient.ErrLocked):
		return 423, "locked", "the notebook is locked"
	case errors.Is(err, nrclient.ErrUnavailable):
		return 503, "noteroot_unavailable", "noteroot is unreachable, so the notes cannot be confirmed and no answer is given from the index"
	case errors.Is(err, indexer.ErrStopped), errors.Is(err, nrclient.ErrTokenRejected):
		return 503, "token_rejected", "noteroot rejected the sidecar's token (expired or revoked): mint a new one and restart the sidecar"
	case errors.Is(err, indexer.ErrRefused), errors.Is(err, nrclient.ErrEncryptedRefused):
		return 409, "encrypted", "the notebook is encrypted or its encryption flag is unknown: the assistant does not serve it"
	case errors.Is(err, provider.ErrUnauthorized):
		return 502, "provider_unauthorized", "the provider rejected the API key: check ai.provider.api_key_env"
	case errors.Is(err, provider.ErrRateLimited):
		return 502, "provider_rate_limited", "the provider is rate limiting; try again later"
	case errors.Is(err, provider.ErrUnavailable):
		return 502, "provider_unavailable", "the provider is unavailable; try again later"
	case errors.Is(err, context.DeadlineExceeded):
		return 504, "timeout", "the run took too long"
	}
	return 500, "internal", "the assistant failed; see the sidecar log"
}

func cleanHeading(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > maxHeadingRunes {
		s = string([]rune(s)[:maxHeadingRunes])
	}
	return strings.TrimSpace(s)
}

func validQuestion(q string) bool {
	return strings.TrimSpace(q) != "" && len(q) <= MaxQuestionBytes && utf8.ValidString(q) && !strings.ContainsRune(q, 0)
}

func newRunID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Start refuses or accepts a question and reserves a run. Every refusal that
// can be decided without noteroot or the provider happens here, before any
// outbound call: no provider (nothing is ever dialed), no cloud opt-in, an
// unservable notebook, the per-day run cap and the per-month spend cap. An
// accepted run writes a zero-cost ledger row at once, so the daily count
// survives a purge of the run table.
func (c *Chat) Start(in Input) (string, error) {
	if c.o.Provider == nil || !c.o.Provider.Configured() {
		return "", ErrNoProvider
	}
	if !c.o.ProviderAllowed {
		return "", ErrProviderNotAllowed
	}
	if !validQuestion(in.Question) {
		return "", ErrBadQuestion
	}
	in.AnchorHeading = cleanHeading(in.AnchorHeading)
	if err := c.o.Index.Ready(); err != nil {
		return "", err
	}
	now := c.o.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, w := range c.pending {
		if now.Sub(w.at) > pendingTTL {
			c.expire(id, now)
		}
	}
	if len(c.pending) >= maxWaiting {
		return "", ErrBusy
	}
	u := now.UTC()
	// The worst case of this run is held in the ledger until it settles, so
	// runs that start together cannot jointly pass the monthly cap.
	reserve := provider.Cost(c.o.ProviderCfg, provider.Usage{In: c.o.MaxInputTokens, Out: c.o.MaxOutputTokens})
	if c.o.DailyRuns > 0 {
		n, err := c.o.Store.LedgerRunsSince(dayStart(u))
		if err != nil {
			return "", err
		}
		if n >= c.o.DailyRuns {
			return "", ErrDailyCap
		}
	}
	if c.o.MonthlyUSD > 0 {
		usd, err := c.o.Store.LedgerUSDSince(monthStart(u))
		if err != nil {
			return "", err
		}
		if usd >= c.o.MonthlyUSD || usd+reserve > c.o.MonthlyUSD {
			return "", ErrMonthlyCap
		}
	}
	id := newRunID()
	if err := c.o.Store.AddLedger(store.Ledger{RunID: id, At: now.Unix(), Model: c.o.Provider.Model(), USD: reserve}); err != nil {
		return "", err
	}
	c.pending[id] = waiting{in: in, at: now}
	return id, nil
}

// dayStart and monthStart are the UTC boundaries the caps count from.
func dayStart(u time.Time) int64 {
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).Unix()
}

func monthStart(u time.Time) int64 {
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC).Unix()
}

// Usage is the spend and run count of the current UTC day and month, with the
// caps they are held against (0 means no cap).
type Usage struct {
	DayRuns   int     `json:"day_runs"`
	DayCap    int     `json:"day_cap"`
	DayUSD    float64 `json:"day_usd"`
	MonthRuns int     `json:"month_runs"`
	MonthUSD  float64 `json:"month_usd"`
	MonthCap  float64 `json:"month_cap"`
}

// Usage reads the ledger with the same boundaries Start enforces the caps on.
func (c *Chat) Usage() (Usage, error) {
	u := c.o.Now().UTC()
	day, month := dayStart(u), monthStart(u)
	out := Usage{DayCap: c.o.DailyRuns, MonthCap: c.o.MonthlyUSD}
	var err error
	if out.DayRuns, err = c.o.Store.LedgerRunsSince(day); err != nil {
		return Usage{}, err
	}
	if out.DayUSD, err = c.o.Store.LedgerUSDSince(day); err != nil {
		return Usage{}, err
	}
	if out.MonthRuns, err = c.o.Store.LedgerRunsSince(month); err != nil {
		return Usage{}, err
	}
	if out.MonthUSD, err = c.o.Store.LedgerUSDSince(month); err != nil {
		return Usage{}, err
	}
	return out, nil
}

// Run is an accepted question, claimed once.
type Run struct {
	c  *Chat
	id string
	in Input
}

// ID is the run id.
func (r *Run) ID() string { return r.id }

// Claim takes a run reserved by Start; a second Claim of the same id fails.
func (c *Chat) Claim(id string) (*Run, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w, ok := c.pending[id]
	if ok && c.o.Now().Sub(w.at) > pendingTTL {
		c.expire(id, c.o.Now())
		ok = false
	}
	if !ok {
		return nil, ErrUnknownRun
	}
	if c.running >= c.o.MaxConcurrent {
		return nil, ErrBusy
	}
	delete(c.pending, id)
	c.running++
	return &Run{c: c, id: id, in: w.in}, nil
}

// expire drops a run nobody claimed and releases its reservation. The caller
// holds c.mu.
func (c *Chat) expire(id string, now time.Time) {
	delete(c.pending, id)
	if err := c.o.Store.SettleLedger(store.Ledger{RunID: id, At: now.Unix(), Model: c.o.Provider.Model()}); err != nil {
		c.o.Log.Error("reservation not released", "run_id", id, "err", err)
	}
}

func (c *Chat) release() {
	c.mu.Lock()
	c.running--
	c.mu.Unlock()
}

// Runs lists the newest runs.
func (c *Chat) Runs(limit int) ([]RunInfo, error) {
	rs, err := c.o.Store.RecentRuns(limit)
	if err != nil {
		return nil, err
	}
	out := make([]RunInfo, 0, len(rs))
	for _, r := range rs {
		out = append(out, RunInfo{RunID: r.ID, CreatedAt: r.CreatedAt, QuestionLen: r.QuestionLen, Status: r.Status, Retrieved: json.RawMessage(r.Retrieved)})
	}
	return out, nil
}

var idOK = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

type retrievedRow struct {
	Path      string `json:"path"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
	ETag      string `json:"etag"`
}

// Stream runs the question and sends events: retrieval first, then token,
// citation, usage and done, or a single error event. It returns an error only
// when send fails (the client left) or ctx ended; every other failure is an
// error event. rid is the proxied request id, carried into the log and into
// noteroot's own.
func (r *Run) Stream(ctx context.Context, rid string, send func(Event) error) error {
	c := r.c
	defer c.release()
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	if idOK.MatchString(rid) {
		ctx = nrclient.WithRequestID(ctx, rid)
	} else {
		rid = ""
	}
	log := c.o.Log.With("run_id", r.id, "notebook", c.o.Slug, "request_id", rid)
	var sendErr error
	out := func(name string, data any) error {
		if sendErr == nil {
			sendErr = send(Event{Name: name, Data: data})
		}
		return sendErr
	}
	qlen := utf8.RuneCountInString(r.in.Question)
	t0 := time.Now()

	var (
		chunks             []store.Chunk
		answer             strings.Builder
		status             = "error"
		usage              provider.Usage
		usd                float64
		retrievalMS, genMS int64
		withhold           bool // a cited note was refused after the answer: keep no text
		settled            bool
	)
	// Every exit releases the reservation made at Start (at zero cost unless
	// the generation settled it below).
	defer func() {
		if !settled {
			if err := c.o.Store.SettleLedger(store.Ledger{RunID: r.id, At: c.o.Now().Unix(), Model: c.o.Provider.Model()}); err != nil {
				log.Error("reservation not released", "err", err)
			}
		}
	}()
	finish := func() {
		rows := make([]retrievedRow, 0, len(chunks))
		for _, ch := range chunks {
			rows = append(rows, retrievedRow{ch.Path, ch.LineStart, ch.LineEnd, ch.ETag})
		}
		b, _ := json.Marshal(rows)
		// The run is linked to every retrieved note, not only the cited ones:
		// locking any of them must remove the answer derived from it.
		ans, links := answer.String(), retrievedPaths(chunks)
		if withhold {
			ans, links, b = "", nil, []byte("[]")
		}
		err := c.o.Store.PutRun(store.Run{ID: r.id, CreatedAt: c.o.Now().Unix(), QuestionLen: qlen, Status: status, Retrieved: string(b), Answer: ans}, links)
		if err != nil {
			log.Error("run audit row not written", "err", err)
		}
		log.Info("run finished", "question_len", qlen, "chunks", len(chunks), "tokens_in", usage.In, "tokens_out", usage.Out,
			"usd", usd, "retrieval_ms", retrievalMS, "generation_ms", genMS, "status", status)
	}
	// abort ends the run on err: silently for a client that left, with one
	// error event otherwise.
	abort := func(err error) error {
		if errors.Is(err, context.Canceled) || sendErr != nil {
			status = "cancelled"
			finish()
			if sendErr != nil {
				return sendErr
			}
			return err
		}
		_, code, msg := Failure(err)
		if code == "internal" {
			log.Error("run failed", "err", err)
		} else {
			log.Warn("run failed", "code", code, "err", err)
		}
		finish()
		return out("error", ErrorData{Code: code, Message: msg})
	}

	res, err := c.o.Retriever.Retrieve(ctx, retrieve.Request{Question: r.in.Question, AnchorPath: r.in.AnchorPath, AnchorHeading: r.in.AnchorHeading})
	retrievalMS = time.Since(t0).Milliseconds()
	if err != nil {
		return abort(err)
	}
	chunks = c.fit(r.in.Question, res.Chunks)
	srcs := make([]Source, len(chunks))
	for i, ch := range chunks {
		srcs[i] = Source{ch.Path, ch.LineStart, ch.LineEnd}
	}
	if out("retrieval", RetrievalData{Chunks: srcs, Degraded: res.Degraded}) != nil {
		return abort(sendErr)
	}
	if len(chunks) == 0 {
		answer.WriteString(noContext)
		status = "no_context"
		_ = out("token", TokenData{noContext}) // a send failure surfaces below
		_ = out("usage", UsageData{})
		finish()
		return out("done", DoneData{RunID: r.id, Status: status})
	}

	user := prompt.Build(r.in.Question, chunks)
	lb := &lineBuffer{emit: func(s string) error {
		answer.WriteString(s)
		return out("token", TokenData{s})
	}}
	t1 := time.Now()
	u, perr := c.o.Provider.Stream(ctx, provider.Request{System: prompt.System, User: user, MaxOutputTokens: c.o.MaxOutputTokens}, lb.Write)
	if ferr := lb.Flush(); perr == nil {
		perr = ferr
	}
	genMS = time.Since(t1).Milliseconds()
	// With no usable output the reservation is released at zero cost.
	led := store.Ledger{RunID: r.id, At: c.o.Now().Unix(), Model: c.o.Provider.Model()}
	if perr == nil || answer.Len() > 0 {
		usage = u
		if usage.In == 0 && usage.Out == 0 {
			usage = provider.Usage{In: prompt.Tokens(prompt.System, user), Out: chunker.Tokens(answer.String())}
		}
		usd = provider.Cost(c.o.ProviderCfg, usage)
		led.TokensIn, led.TokensOut, led.USD = usage.In, usage.Out, usd
	}
	// A failed settle leaves the worst-case reservation in the ledger, so the
	// monthly cap errs high and later runs are refused sooner, never later.
	if err := c.o.Store.SettleLedger(led); err != nil {
		log.Error("ledger row not written; the reservation stays", "err", err)
	}
	settled = true
	if perr != nil {
		return abort(perr)
	}
	if out("usage", UsageData{TokensIn: usage.In, TokensOut: usage.Out, USD: usd}) != nil {
		return abort(sendErr)
	}

	cites, dropped := c.verifiedCitations(ctx, log, answer.String(), chunks)
	withhold = dropped
	for _, ci := range cites {
		if out("citation", CitationData{ci.Path, ci.From, ci.To}) != nil {
			return abort(sendErr)
		}
	}
	status = "ok"
	if res.Degraded {
		status = "degraded"
	}
	finish()
	return out("done", DoneData{RunID: r.id, Status: status})
}

// fit drops the lowest-ranked chunks until the whole request fits the input cap.
func (c *Chat) fit(question string, cs []store.Chunk) []store.Chunk {
	for len(cs) > 0 && prompt.Tokens(prompt.System, prompt.Build(question, cs)) > c.o.MaxInputTokens {
		cs = cs[:len(cs)-1]
	}
	return cs
}

// verifiedCitations keeps the citations that name a retrieved note and, after
// one more read of that note through noteroot, a note that still exists, is
// not locked and has not changed since it was indexed. If noteroot cannot be
// asked, no citation is shown.
// The second result is true when a cited note failed revalidation (locked or
// gone since retrieval): the run must then keep no answer text at rest.
func (c *Chat) verifiedCitations(ctx context.Context, log *slog.Logger, answer string, chunks []store.Chunk) ([]Citation, bool) {
	known := map[string]bool{}
	var firsts []store.Chunk
	for _, ch := range chunks {
		if !known[ch.Path] {
			known[ch.Path] = true
			firsts = append(firsts, ch)
		}
	}
	cites := citations(answer, known)
	if len(cites) == 0 {
		return nil, false
	}
	cited := map[string]bool{}
	for _, ci := range cites {
		cited[ci.Path] = true
	}
	var probe []store.Chunk
	for _, ch := range firsts {
		if cited[ch.Path] {
			probe = append(probe, ch)
		}
	}
	valid, err := c.o.Index.Revalidate(ctx, probe)
	if err != nil {
		log.Warn("citations withheld: the notes could not be confirmed", "err", err)
		return nil, true
	}
	ok := map[string]bool{}
	for _, ch := range valid {
		ok[ch.Path] = true
	}
	var out []Citation
	for _, ci := range cites {
		if ok[ci.Path] {
			out = append(out, ci)
		}
	}
	return out, len(valid) < len(probe)
}

func retrievedPaths(chunks []store.Chunk) []string {
	seen := map[string]bool{}
	var out []string
	for _, ch := range chunks {
		if !seen[ch.Path] {
			seen[ch.Path] = true
			out = append(out, ch.Path)
		}
	}
	return out
}
