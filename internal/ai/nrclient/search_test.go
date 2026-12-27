package nrclient

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestSearch_returnsPathsInRankOrderAndSendsQuery(t *testing.T) {
	var q, limit, auth, rid, route string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q, limit, auth, rid, route = r.URL.Query().Get("q"), r.URL.Query().Get("limit"), r.Header.Get("Authorization"), r.Header.Get("X-Request-Id"), r.URL.Path
		jsonReply(200, `{"query":"x","hits":[{"path":"b.md","rank":-3},{"path":"a/c.md","rank":-2}]}`)(w, r)
	})
	paths, err := c.Search(WithRequestID(context.Background(), "req-9"), "work", `"raft" OR "leader"`, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "b.md" || paths[1] != "a/c.md" {
		t.Fatalf("paths = %v", paths)
	}
	if q != `"raft" OR "leader"` || limit != "50" || auth != "Bearer tok-secret" || rid != "req-9" || route != "/api/v1/n/work/search" {
		t.Errorf("request = q %q limit %q auth %q rid %q route %q", q, limit, auth, rid, route)
	}
}

func TestSearch_classifiesFailures(t *testing.T) {
	cases := []struct {
		name string
		h    http.HandlerFunc
		want error
	}{
		{"locked", jsonReply(423, `{"error":"x"}`), ErrLocked},
		{"encryption locked", jsonReply(423, `{"code":"encryption_locked"}`), ErrEncryptionLocked},
		{"token", jsonReply(401, `{}`), ErrTokenRejected},
		{"bad query", jsonReply(400, `{"error":"bad query"}`), ErrRequest},
		{"down", jsonReply(503, `{}`), ErrUnavailable},
		{"garbage", jsonReply(200, `not json`), ErrBadResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := serve(t, tc.h)
			if _, err := c.Search(context.Background(), "work", "x", 10); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSearch_refusesBadSlugAndEmptyQueryWithoutARequest(t *testing.T) {
	called := false
	c := serve(t, func(http.ResponseWriter, *http.Request) { called = true })
	if _, err := c.Search(context.Background(), "../x", "q", 5); !errors.Is(err, ErrRequest) {
		t.Errorf("slug err = %v", err)
	}
	if _, err := c.Search(context.Background(), "work", "  ", 5); !errors.Is(err, ErrRequest) {
		t.Errorf("empty query err = %v", err)
	}
	if called {
		t.Error("a request was sent")
	}
}

func TestSearch_clampsLimitAndCancels(t *testing.T) {
	var limit string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		limit = r.URL.Query().Get("limit")
		jsonReply(200, `{"hits":[]}`)(w, r)
	})
	if _, err := c.Search(context.Background(), "work", "x", 5000); err != nil || limit != "200" {
		t.Fatalf("err %v limit %q", err, limit)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Search(ctx, "work", "x", 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
