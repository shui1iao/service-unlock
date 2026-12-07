package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// Use only on the foreground terminal, before any probe or route discovery.
func chooseFamily(in io.Reader, out io.Writer) (string, error) {
	s := bufio.NewScanner(in)
	if _, err := fmt.Fprintln(out, "Select network: [4] IPv4   [6] IPv6   [b] Both (default)"); err != nil {
		return "", err
	}
	for {
		if _, err := fmt.Fprint(out, "Choice [4/6/b]: "); err != nil {
			return "", err
		}
		if !s.Scan() {
			if err := s.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
		switch strings.ToLower(strings.TrimSpace(s.Text())) {
		case "4", "v4", "ipv4":
			return "4", nil
		case "6", "v6", "ipv6":
			return "6", nil
		case "", "b", "both", "auto":
			return "auto", nil
		}
		if _, err := fmt.Fprintln(out, "Enter 4, 6 or b."); err != nil {
			return "", err
		}
	}
}
