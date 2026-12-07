package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestTTYFamilyChoicesBeforeChecks(t *testing.T) {
	for _, tc := range []struct{ input, want string }{{"4\n", "4"}, {"6\n", "6"}, {"b\n", "auto"}, {"\n", "auto"}, {"IPv4\n", "4"}, {"bad\nIPv6\n", "6"}, {"both\n", "auto"}} {
		var out bytes.Buffer
		got, err := chooseFamily(strings.NewReader(tc.input), &out)
		if err != nil || got != tc.want || !strings.Contains(out.String(), "Choice [4/6/b]") {
			t.Fatal(tc, got, err, out.String())
		}
	}
	if _, err := chooseFamily(strings.NewReader(""), io.Discard); !errors.Is(err, io.EOF) {
		t.Fatal("EOF must not start checks", err)
	}
	if _, err := chooseFamily(strings.NewReader("4\n"), badWriter{}); err == nil {
		t.Fatal("prompt write error ignored")
	}
}

type badWriter struct{}

func (badWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
