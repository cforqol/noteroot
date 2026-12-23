package resources

import (
	"bytes"
	"fmt"
	"strings"
)

// AudioHeadLen is the number of leading bytes callers must supply to
// CheckAudio.
const AudioHeadLen = 32

// audioKinds maps every accepted audio media type to its canonical type.
// Anything else under "audio/" is neither embedded as a player nor served
// inline, and cannot be uploaded.
var audioKinds = map[string]string{
	"audio/webm":  "audio/webm",
	"audio/ogg":   "audio/ogg",
	"audio/mp4":   "audio/mp4",
	"audio/x-m4a": "audio/mp4",
	"audio/aac":   "audio/mp4",
	"audio/mpeg":  "audio/mpeg",
	"audio/mp3":   "audio/mpeg",
	"audio/wav":   "audio/wav",
	"audio/x-wav": "audio/wav",
	"audio/wave":  "audio/wav",
	"audio/flac":  "audio/flac",
}

// AudioKind reports the canonical type of an allowlisted audio media type
// (already reduced with BaseMIME).
func AudioKind(base string) (string, bool) {
	c, ok := audioKinds[strings.ToLower(base)]
	return c, ok
}

// SniffAudio recognises an audio container from its leading bytes and
// returns the canonical media type for it. WebM and Matroska video share
// the EBML signature, so a declared type has to decide between them.
func SniffAudio(head []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return "audio/webm", true
	case bytes.HasPrefix(head, []byte("OggS")):
		return "audio/ogg", true
	case len(head) >= 8 && bytes.Equal(head[4:8], []byte("ftyp")):
		return "audio/mp4", true
	case bytes.HasPrefix(head, []byte("ID3")):
		return "audio/mpeg", true
	case len(head) >= 2 && head[0] == 0xFF && head[1]&0xE0 == 0xE0:
		return "audio/mpeg", true
	case len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WAVE")):
		return "audio/wav", true
	case bytes.HasPrefix(head, []byte("fLaC")):
		return "audio/flac", true
	}
	return "", false
}

// CheckAudio enforces the audio rules for one upload: a declared type
// under "audio/" must be allowlisted and the leading bytes must be that
// container. Other types pass untouched. A mismatch is ErrBadMIME.
func CheckAudio(declared string, head []byte) error {
	base, ok := BaseMIME(declared)
	if !ok || !strings.HasPrefix(base, "audio/") {
		return nil
	}
	want, ok := AudioKind(base)
	if !ok {
		return fmt.Errorf("%w: %q is not an accepted audio type", ErrBadMIME, base)
	}
	if got, ok := SniffAudio(head); !ok || got != want {
		return fmt.Errorf("%w: content is not %s", ErrBadMIME, want)
	}
	return nil
}
