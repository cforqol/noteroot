package resources

import (
	"errors"
	"testing"
)

func TestStatusErrorText(t *testing.T) {
	e := error(&StatusError{Op: "put", Status: 503, Body: "slow down"})
	if e.Error() != "s3: put status 503: slow down" {
		t.Fatalf("got %q", e.Error())
	}
	e = &StatusError{Op: "head", Status: 403}
	if e.Error() != "s3: head status 403" {
		t.Fatalf("got %q", e.Error())
	}
	var se *StatusError
	if !errors.As(e, &se) || se.Status != 403 {
		t.Fatal("errors.As failed")
	}
}
