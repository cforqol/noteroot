package platform

import (
	"context"
	"testing"
	"time"
)

func TestToken_labelAndExpiryRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	created, err := db.TokenCreateWith(ctx, "sidecar", "hash-ai", []string{"note:read"},
		TokenOpts{Label: TokenLabelAI, ExpiresAt: exp})
	if err != nil {
		t.Fatalf("TokenCreateWith: %v", err)
	}
	if created.Label != TokenLabelAI || !created.ExpiresAt.Equal(exp) {
		t.Fatalf("created = %+v", created)
	}
	got, err := db.TokenByHash(ctx, "hash-ai")
	if err != nil || got == nil {
		t.Fatalf("lookup = %v, %v", got, err)
	}
	if got.Label != TokenLabelAI || !got.ExpiresAt.Equal(exp) {
		t.Errorf("stored label/expiry = %q / %v, want ai / %v", got.Label, got.ExpiresAt, exp)
	}
	byID, err := db.TokenGet(ctx, created.ID)
	if err != nil || byID == nil || byID.Label != TokenLabelAI {
		t.Errorf("TokenGet = %+v, %v", byID, err)
	}
	list, _ := db.TokenList(ctx)
	if len(list) != 1 || list[0].Label != TokenLabelAI || !list[0].ExpiresAt.Equal(exp) {
		t.Errorf("list = %+v", list)
	}
	if got.Expired(exp.Add(-time.Second)) {
		t.Error("expired before its expiry")
	}
	if !got.Expired(exp) || !got.Expired(exp.Add(time.Hour)) {
		t.Error("not expired at or after its expiry")
	}
}

func TestToken_noExpiryNeverExpires(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	tok, err := db.TokenCreate(ctx, "plain", "hash-plain", []string{"note:read"})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Label != "" || !tok.ExpiresAt.IsZero() || tok.Expired(time.Now().Add(100*365*24*time.Hour)) {
		t.Errorf("plain token = %+v", tok)
	}
}

// A platform.db written before labels and expiry existed opens, and its
// tokens read back as unlabelled and without expiry.
func TestToken_oldRowsReadAsUnlabelled(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO api_tokens(id, name, hash, scopes, created_at) VALUES ('x', 'old', 'h-old', 'note:read', 1)`); err != nil {
		t.Fatal(err)
	}
	tok, err := db.TokenByHash(ctx, "h-old")
	if err != nil || tok == nil {
		t.Fatalf("lookup = %v, %v", tok, err)
	}
	if tok.Label != "" || !tok.ExpiresAt.IsZero() {
		t.Errorf("old row = %+v", tok)
	}
}
