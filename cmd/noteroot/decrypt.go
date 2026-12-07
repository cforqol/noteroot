package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

const decryptUsage = `usage: noteroot decrypt <notebook-dir> --out <dir> [--password-file <file>]

Writes a decrypted copy of an encrypted notebook (notes, trash, attachments)
to <dir>. The notebook is not modified and the server need not be running.
The password is read from --password-file, else $NOTEROOT_ENCRYPTION_PASSWORD,
else one line of standard input.
`

// runDecrypt implements "noteroot decrypt" and returns the exit code.
// Passwords are never printed; errors name notebook-relative files only.
func runDecrypt(args []string, stdin io.Reader, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("decrypt", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "")
	pwFile := fs.String("password-file", "", "")
	// Accept the notebook directory before or after the flags.
	var dir string
	rest := args
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		dir, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		_, _ = fmt.Fprint(stderr, decryptUsage)
		return 2
	}
	if dir == "" && fs.NArg() == 1 {
		dir = fs.Arg(0)
	} else if fs.NArg() > 0 {
		dir = "" // stray arguments: fall through to usage
	}
	if dir == "" {
		_, _ = fmt.Fprint(stderr, decryptUsage)
		return 2
	}
	if *out == "" {
		_, _ = fmt.Fprintln(stderr, "decrypt: --out is required")
		_, _ = fmt.Fprint(stderr, decryptUsage)
		return 2
	}

	l := notebooks.NewLayout(dir)
	var m notebooks.Manifest
	if _, err := toml.DecodeFile(l.Manifest(), &m); err != nil {
		_, _ = fmt.Fprintf(stderr, "decrypt: cannot read %s in the notebook directory\n", notebooks.ManifestFile)
		return 1
	}
	if !m.Encrypted() {
		_, _ = fmt.Fprintln(stderr, "decrypt: this notebook is not encrypted")
		return 1
	}
	params, err := m.Encryption.Params()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "decrypt: the notebook's encryption settings are invalid")
		return 1
	}

	pw, err := readDecryptPassword(*pwFile, stdin, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "decrypt: %v\n", err)
		return 1
	}
	key, err := params.Unlock([]byte(pw))
	if err != nil {
		if errors.Is(err, crypt.ErrWrongPassword) {
			_, _ = fmt.Fprintln(stderr, "decrypt: wrong password")
		} else {
			_, _ = fmt.Fprintln(stderr, "decrypt: could not derive the key")
		}
		return 1
	}
	defer key.Zero()

	n, err := notebooks.DecryptTo(context.Background(), l, key, *out)
	if err != nil {
		var ce *notebooks.ConvertError
		if errors.As(err, &ce) {
			_, _ = fmt.Fprintf(stderr, "decrypt: failed at %s (corrupt, or wrong key)\n", ce.Path)
		} else {
			_, _ = fmt.Fprintf(stderr, "decrypt: %v\n", err)
		}
		return 1
	}
	abs, _ := filepath.Abs(*out)
	_, _ = fmt.Fprintf(stdout, "decrypted %d file(s) to %s\n", n, abs)
	return 0
}

func readDecryptPassword(file string, stdin io.Reader, getenv func(string) string) (string, error) {
	var pw string
	switch {
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", errors.New("cannot read the password file")
		}
		pw = string(b)
	case getenv("NOTEROOT_ENCRYPTION_PASSWORD") != "":
		pw = getenv("NOTEROOT_ENCRYPTION_PASSWORD")
	default:
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		pw = line
	}
	pw = strings.TrimRight(pw, "\r\n")
	if pw == "" {
		return "", errors.New("no password given")
	}
	return pw, nil
}
