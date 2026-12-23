package resources

import (
	"bytes"
	"errors"
	"testing"
)

func pad(b []byte) []byte { return append(b, bytes.Repeat([]byte{0}, 32)...) }

func TestSniffAudio_containers(t *testing.T) {
	cases := []struct {
		name string
		head []byte
		want string
		ok   bool
	}{
		{"webm", pad([]byte{0x1A, 0x45, 0xDF, 0xA3}), "audio/webm", true},
		{"ogg", pad([]byte("OggS")), "audio/ogg", true},
		{"mp4", pad([]byte("\x00\x00\x00\x18ftypM4A ")), "audio/mp4", true},
		{"mp3 id3", pad([]byte("ID3\x04")), "audio/mpeg", true},
		{"mp3 frame", pad([]byte{0xFF, 0xFB, 0x90}), "audio/mpeg", true},
		{"wav", pad([]byte("RIFF\x24\x00\x00\x00WAVEfmt ")), "audio/wav", true},
		{"flac", pad([]byte("fLaC")), "audio/flac", true},
		{"riff but avi", pad([]byte("RIFF\x24\x00\x00\x00AVI LIST")), "", false},
		{"html", []byte("<!doctype html><script>alert(1)</script>"), "", false},
		{"truncated", []byte{0x1A, 0x45}, "", false},
		{"empty", nil, "", false},
		{"ff without sync", pad([]byte{0xFF, 0x10}), "", false},
	}
	for _, c := range cases {
		got, ok := SniffAudio(c.head)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: SniffAudio = %q,%v want %q,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestAudioKind_allowlistAndAliases(t *testing.T) {
	ok := map[string]string{
		"audio/webm": "audio/webm", "audio/ogg": "audio/ogg", "audio/mp4": "audio/mp4",
		"audio/x-m4a": "audio/mp4", "audio/aac": "audio/mp4", "audio/mpeg": "audio/mpeg",
		"audio/mp3": "audio/mpeg", "audio/wav": "audio/wav", "audio/x-wav": "audio/wav",
		"audio/wave": "audio/wav", "audio/flac": "audio/flac",
	}
	for in, want := range ok {
		if got, found := AudioKind(in); !found || got != want {
			t.Errorf("AudioKind(%q) = %q,%v want %q", in, got, found, want)
		}
	}
	for _, in := range []string{"audio/x-foo", "audio/x-custom-codec", "audio/", "video/webm", "image/png", ""} {
		if _, found := AudioKind(in); found {
			t.Errorf("AudioKind(%q) must not be allowlisted", in)
		}
	}
}

func TestCheckAudio(t *testing.T) {
	webm := pad([]byte{0x1A, 0x45, 0xDF, 0xA3})
	cases := []struct {
		name, mime string
		head       []byte
		bad        bool
	}{
		{"webm ok with params", "audio/webm;codecs=opus", webm, false},
		{"alias mp3 ok", "audio/mp3", pad([]byte("ID3")), false},
		{"non-audio untouched", "image/png", []byte("whatever"), false},
		{"video untouched", "video/webm", webm, false},
		{"empty mime untouched", "", nil, false},
		{"unknown audio type", "audio/x-foo", webm, true},
		{"container mismatch", "audio/ogg", webm, true},
		{"html named audio", "audio/webm", []byte("<html>"), true},
		{"empty body", "audio/webm", nil, true},
	}
	for _, c := range cases {
		err := CheckAudio(c.mime, c.head)
		if c.bad && !errors.Is(err, ErrBadMIME) {
			t.Errorf("%s: err = %v, want ErrBadMIME", c.name, err)
		}
		if !c.bad && err != nil {
			t.Errorf("%s: unexpected %v", c.name, err)
		}
	}
}

func TestInlineSafe_audioAllowlistOnly(t *testing.T) {
	if base, ok := InlineSafe("audio/x-m4a"); base != "audio/mp4" || !ok {
		t.Errorf("x-m4a = %q,%v want audio/mp4 inline", base, ok)
	}
	for _, in := range []string{"audio/x-foo", "audio/x-custom-codec"} {
		if base, ok := InlineSafe(in); base != "application/octet-stream" || ok {
			t.Errorf("InlineSafe(%q) = %q,%v want octet-stream attachment", in, base, ok)
		}
	}
}
