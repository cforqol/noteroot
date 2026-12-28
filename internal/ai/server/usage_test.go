package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/ai/chat"
)

const usagePath = "/usage"

func TestChat_usageReadsTheLedger(t *testing.T) {
	g := newChatRig(t, func(o *chat.Options) { o.DailyRuns, o.MonthlyUSD = 7, 3 })
	g.note("raft.md", "raft leader")
	g.index()
	if code, _, _ := g.ask("raft"); code != 200 {
		t.Fatal(code)
	}
	rec := g.do("GET", usagePath, "")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("usage = %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	var u chat.Usage
	if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
		t.Fatal(err)
	}
	if u.DayRuns != 1 || u.MonthRuns != 1 || u.DayCap != 7 || u.MonthCap != 3 || u.MonthUSD != u.DayUSD {
		t.Errorf("usage = %+v", u)
	}
	for _, k := range []string{"day_runs", "day_cap", "day_usd", "month_runs", "month_usd", "month_cap"} {
		if !strings.Contains(rec.Body.String(), `"`+k+`"`) {
			t.Errorf("%s missing: %s", k, rec.Body)
		}
	}
}

func TestChat_usageIsGetOnlyAndGuarded(t *testing.T) {
	g := newChatRig(t, nil)
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if rec := g.do(m, usagePath, ""); rec.Code != 405 {
			t.Errorf("%s = %d", m, rec.Code)
		}
	}
	req := httptest.NewRequest("GET", usagePath, nil)
	req.Header.Set(NotebookHeader, "work")
	rec := httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no secret = %d", rec.Code)
	}
	req = httptest.NewRequest("GET", usagePath, nil)
	req.Header.Set(SecretHeader, proxySecret)
	rec = httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("no notebook = %d", rec.Code)
	}
}

func TestChat_usageStoreFailureIsAnOpaque500(t *testing.T) {
	g := newChatRig(t, nil)
	_ = g.st.Close()
	rec := g.do("GET", usagePath, "")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "the assistant failed; see the sidecar log") || strings.Contains(rec.Body.String(), "store:") {
		t.Errorf("usage on a failing store = %d %s", rec.Code, rec.Body)
	}
}

func TestChat_usageWithoutAChatBackendAnswers503(t *testing.T) {
	r := newRig(t, nil)
	if rec := r.do("GET", usagePath, nil, authed(nil)); rec.Code != 503 {
		t.Errorf("no chat = %d", rec.Code)
	}
}
