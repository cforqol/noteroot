//go:build !unix

package diskspace

// Probe is not available here: the caller skips the check and says so.
func Probe(string) (Usage, error) { return Usage{}, ErrUnsupported }
