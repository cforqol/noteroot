package httpapi

import (
	"errors"
	"fmt"
	"regexp"
	"time"
	"unicode"

	"noteroot/internal/frontmatter"
)

// The provenance block of an AI note (design 9). The sidecar builds it with a
// YAML encoder; noteroot checks it again on every write an AI-labelled token
// makes under ai/ (#239), so a sidecar bug or a poisoned answer cannot add
// keys, drop the markers a review depends on, or break out of the block.

var (
	aiNoteKeys = map[string]bool{
		"source": true, "model": true, "generated_at": true, "run_id": true, "prompt_hash": true,
		"question": true, "retrieved_from": true, "confidence": true, "tags": true, "title": true, "id": true,
	}
	aiNoteRequired = []string{"source", "model", "generated_at", "run_id", "confidence", "tags"}
	aiConfidences  = map[string]bool{"grounded": true, "partial": true, "speculative": true}
	aiTagRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,63}$`)
)

const (
	aiMaxQuestion = 1000
	aiMaxField    = 256
	aiMaxTags     = 20
	aiMaxSources  = 50
)

// validateAINote reports why src is not an acceptable AI note, or nil.
func validateAINote(src []byte) error {
	if _, _, ok := frontmatter.Split(src); !ok {
		return errors.New("an AI note needs a terminated frontmatter block")
	}
	doc := frontmatter.Parse(src)
	if doc.Err != nil {
		return errors.New("frontmatter is not valid YAML")
	}
	for k := range doc.Meta {
		if !aiNoteKeys[k] {
			return fmt.Errorf("frontmatter key %q is not allowed", k)
		}
	}
	for _, k := range aiNoteRequired {
		if _, ok := doc.Meta[k]; !ok {
			return fmt.Errorf("frontmatter key %q is required", k)
		}
	}
	if doc.Meta["source"] != "ai" {
		return errors.New("frontmatter source must be ai")
	}
	for _, k := range []string{"model", "run_id", "prompt_hash", "title"} {
		if v, ok := doc.Meta[k]; ok {
			if err := plainString(k, v, aiMaxField); err != nil {
				return err
			}
		}
	}
	if v, ok := doc.Meta["question"]; ok {
		s, isStr := v.(string)
		if !isStr || len(s) > aiMaxQuestion {
			return errors.New("frontmatter question must be a string of at most 1000 bytes")
		}
	}
	switch v := doc.Meta["generated_at"].(type) {
	case time.Time:
	case string:
		if _, err := time.Parse(time.RFC3339, v); err != nil {
			return errors.New("frontmatter generated_at must be an RFC 3339 time")
		}
	default:
		return errors.New("frontmatter generated_at must be an RFC 3339 time")
	}
	if c, _ := doc.Meta["confidence"].(string); !aiConfidences[c] {
		return errors.New("frontmatter confidence must be grounded, partial or speculative")
	}
	tags, ok := doc.Meta["tags"].([]any)
	if !ok || len(tags) > aiMaxTags {
		return errors.New("frontmatter tags must be a list of at most 20 tags")
	}
	for _, t := range tags {
		if s, ok := t.(string); !ok || !aiTagRe.MatchString(s) {
			return errors.New("frontmatter tags hold an invalid tag")
		}
	}
	if v, ok := doc.Meta["retrieved_from"]; ok {
		return validateSources(v)
	}
	return nil
}

func validateSources(v any) error {
	list, ok := v.([]any)
	if !ok || len(list) > aiMaxSources {
		return errors.New("frontmatter retrieved_from must be a list of at most 50 entries")
	}
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return errors.New("frontmatter retrieved_from entries must be mappings")
		}
		for k, val := range m {
			switch k {
			case "path", "etag":
				if err := plainString("retrieved_from."+k, val, 512); err != nil {
					return err
				}
			case "lines":
				l, ok := val.([]any)
				if !ok || len(l) != 2 {
					return errors.New("frontmatter retrieved_from lines must be two numbers")
				}
				for _, n := range l {
					if _, isInt := n.(int); !isInt {
						return errors.New("frontmatter retrieved_from lines must be two numbers")
					}
				}
			default:
				return fmt.Errorf("frontmatter retrieved_from key %q is not allowed", k)
			}
		}
	}
	return nil
}

// plainString accepts a single-line string of at most max bytes.
func plainString(key string, v any, max int) error {
	s, ok := v.(string)
	if !ok || len(s) > max {
		return fmt.Errorf("frontmatter %s must be a string of at most %d bytes", key, max)
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf) {
			return fmt.Errorf("frontmatter %s must be a single line", key)
		}
	}
	return nil
}
