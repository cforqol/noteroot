package main

import (
	"bytes"
	"strings"
	"testing"

	"noteroot/internal/login"
)

func TestHashPasswordCommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := runHashPassword(nil, strings.NewReader("correct horse battery\n"), &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	enc := strings.TrimSpace(out.String())
	if strings.Count(out.String(), "\n") != 1 || login.ValidateHash(enc) != nil || !login.Verify("correct horse battery", enc) {
		t.Fatalf("stdout = %q", out.String())
	}
	if errb.Len() != 0 || strings.Contains(out.String()+errb.String(), "correct horse") {
		t.Fatalf("the password leaked or noise on stderr: %q", errb.String())
	}
}

func TestHashPasswordCommand_handlesCRLFAndNoNewline(t *testing.T) {
	for _, in := range []string{"correct horse battery\r\n", "correct horse battery"} {
		var out bytes.Buffer
		if code := runHashPassword(nil, strings.NewReader(in), &out, &bytes.Buffer{}); code != 0 ||
			!login.Verify("correct horse battery", strings.TrimSpace(out.String())) {
			t.Errorf("input %q: exit %d, out %q", in, code, out.String())
		}
	}
}

func TestHashPasswordCommand_refuses(t *testing.T) {
	for name, c := range map[string]struct {
		args  []string
		stdin string
		want  string
	}{
		"empty stdin": {nil, "", "no password"},
		"too short":   {nil, "short\n", "at least 12"},
		"argv":        {[]string{"secret-on-argv"}, "", "usage"},
	} {
		var out, errb bytes.Buffer
		code := runHashPassword(c.args, strings.NewReader(c.stdin), &out, &errb)
		if code == 0 || out.Len() != 0 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: exit %d out %q err %q", name, code, out.String(), errb.String())
		}
		if strings.Contains(errb.String(), "secret-on-argv") || strings.Contains(errb.String(), "short") && name != "too short" {
			t.Errorf("%s: input echoed: %q", name, errb.String())
		}
	}
}
