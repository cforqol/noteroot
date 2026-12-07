package login

import (
	"errors"
	"strings"
	"testing"
)

func TestHashPassword_roundTrip(t *testing.T) {
	enc, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "argon2id$") || strings.Count(enc, "$") != 2 {
		t.Fatalf("encoded = %q", enc)
	}
	if strings.Contains(enc, "correct") {
		t.Fatal("the hash must not contain the password")
	}
	if err := ValidateHash(enc); err != nil {
		t.Fatalf("ValidateHash: %v", err)
	}
	if !Verify("correct horse battery", enc) {
		t.Error("right password rejected")
	}
	if Verify("correct horse batterz", enc) {
		t.Error("wrong password accepted")
	}
	other, _ := HashPassword("correct horse battery")
	if other == enc {
		t.Error("two hashes of one password are identical: salt is not random")
	}
}

func TestHashPassword_rejectsShort(t *testing.T) {
	if _, err := HashPassword("elevenchars"); !errors.Is(err, ErrWeak) {
		t.Fatalf("err = %v, want ErrWeak", err)
	}
	if _, err := HashPassword("twelve chars"); err != nil {
		t.Fatalf("12 characters rejected: %v", err)
	}
}

func TestValidateHash_rejectsMalformed(t *testing.T) {
	good, _ := HashPassword("correct horse battery")
	parts := strings.Split(good, "$")
	for name, in := range map[string]string{
		"empty":        "",
		"plain text":   "hunter2hunter2",
		"wrong scheme": "bcrypt$" + parts[1] + "$" + parts[2],
		"two parts":    "argon2id$" + parts[1],
		"bad salt":     "argon2id$!!!$" + parts[2],
		"bad hash":     "argon2id$" + parts[1] + "$!!!",
		"short hash":   "argon2id$" + parts[1] + "$AAAA",
		"short salt":   "argon2id$AAAA$" + parts[2],
	} {
		if err := ValidateHash(in); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
	if Verify("correct horse battery", "garbage") {
		t.Error("Verify accepted a malformed hash")
	}
}

func TestValidateUser(t *testing.T) {
	for _, ok := range []string{"admin", "Albert Wong", "a", strings.Repeat("x", 64), "名前"} {
		if err := ValidateUser(ok); err != nil {
			t.Errorf("ValidateUser(%q) = %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"empty":      "",
		"too long":   strings.Repeat("x", 65),
		"control":    "ad\x00min",
		"newline":    "ad\nmin",
		"edge space": " admin",
	} {
		if err := ValidateUser(bad); err == nil {
			t.Errorf("%s: ValidateUser(%q) accepted", name, bad)
		}
	}
}

func TestUserEqual_constantTimeSemantics(t *testing.T) {
	if !UserEqual("admin", "admin") || UserEqual("admin", "admiN") || UserEqual("admin", "") {
		t.Error("UserEqual wrong")
	}
}

func TestBurn_doesNotPanic(t *testing.T) {
	Burn("whatever") // equalises timing for unknown users
}
