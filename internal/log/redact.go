package log

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// redacted carries a rewritten message while still unwrapping to the
// original error, so errors.Is/As keep working on the result.
type redacted struct {
	msg string
	err error
}

func (r *redacted) Error() string { return r.msg }
func (r *redacted) Unwrap() error { return r.err }

// RedactURLs returns err with any request URL it carries cut down to
// scheme://host. net/http wraps every client failure in a *url.Error
// whose text is the full URL — userinfo, path and query included — and
// for a webhook, a presigned S3 link or a user-supplied fetch target
// that URL is itself a credential that must not reach a log line or a
// response body.
func RedactURLs(err error) error {
	var ue *url.Error
	if err == nil || !errors.As(err, &ue) {
		return err
	}
	safe := "[redacted url]"
	if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
		safe = u.Scheme + "://" + u.Host
	}
	// url.Error prints its URL with %q, so the quoted form differs from
	// the raw one whenever the URL holds a character %q escapes.
	msg := strings.ReplaceAll(err.Error(), strconv.Quote(ue.URL), strconv.Quote(safe))
	return &redacted{msg: strings.ReplaceAll(msg, ue.URL, safe), err: err}
}
