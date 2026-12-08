package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/objstore"
)

func TestVaultError_objectStoreFailuresAreTypedAndQuiet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		text   string
	}{
		{"unavailable", objstore.ErrUnavailable, http.StatusServiceUnavailable, "storage unavailable"},
		{"timeout", objstore.ErrTimeout, http.StatusGatewayTimeout, "storage timed out"},
		{"denied", objstore.ErrAccessDenied, http.StatusBadGateway, "storage access denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, config.AuthNone, nil)
			buf := captureServerLog(srv)
			wrapped := fmt.Errorf("vault: durable put of %q: %w", "private/note.md", tc.err)

			rec := httptest.NewRecorder()
			h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				srv.vaultError(w, r, wrapped)
			}))
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/n/work/note?path=private/note.md", nil))

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != fmt.Sprintf(`{"error":%q}`, tc.text) {
				t.Errorf("body = %s", got)
			}
			assertNoLeak(t, "response", rec.Body.String(), "private/note.md", "vault:", "http", "amz")
			line := lastLine(buf)
			if line["level"] != "WARN" || line["msg"] != "vault operation failed" {
				t.Errorf("log line = %v", line)
			}
			if line["request_id"] != rec.Header().Get("X-Request-Id") || line["request_id"] == "" {
				t.Errorf("request_id = %v, header = %q", line["request_id"], rec.Header().Get("X-Request-Id"))
			}
		})
	}
}

func TestStatusFor_objectStoreErrorsSurviveWrapping(t *testing.T) {
	err := fmt.Errorf("a: %w", fmt.Errorf("b: %w", objstore.ErrTimeout))
	if got := statusFor(err); got != http.StatusGatewayTimeout {
		t.Fatalf("status = %d", got)
	}
	if got := statusFor(errors.New("other")); got != http.StatusBadRequest {
		t.Fatalf("unrelated errors keep 400, got %d", got)
	}
}
