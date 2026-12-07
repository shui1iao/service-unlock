package geo

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"serviceunlock/internal/netx"
)

func TestGoogleSearchOwnFinalResponseAndHKConvention(t *testing.T) {
	for _, tc := range []struct {
		name, final, body, value, region string
		status                           int
		fail                             bool
	}{
		{"ordinary", "https://www.google.com/search?q=cats", "ordinary page", no, "", 200, false},
		{"hk-no-captcha", "https://www.google.com.hk/search?q=cats", "ordinary page", yes, "CN", 200, false},
		{"bare-hk", "https://google.com.hk/", "ordinary page", yes, "CN", 200, false},
		{"hk-captcha", "https://www.google.com.hk/sorry/index", "unusual traffic from this network", yes, "CN", 403, false},
		{"captcha", "https://www.google.com/sorry/index", "unusual traffic from this network", yes, "", 403, false},
		{"hk-link-not-redirect", "https://www.google.com/search", `<a href="https://www.google.com.hk/">HK</a> "countryCode":"CN"`, no, "", 200, false},
		{"us-default-not-country", "https://www.google.com/search", `"hl":"en-US" "countryCode":"US"`, no, "", 200, false},
		{"hk-forbidden", "https://www.google.com.hk/search", "Forbidden", "", "", 403, true},
		{"hk-429", "https://www.google.com.hk/search", "unusual traffic from", "", "", 429, true},
		{"hk-500", "https://www.google.com.hk/search", "unusual traffic from", "", "", 500, true},
		{"hk-empty", "https://www.google.com.hk/search", "", "", "", 200, true},
		{"hk-challenge", "https://www.google.com.hk/search", "just a moment unusual traffic from", "", "", 200, true},
		{"hk-sorry-no-marker", "https://www.google.com.hk/sorry/index", "ordinary page", "", "", 200, true},
		{"consent", "https://consent.google.com/", "ordinary page", "", "", 200, true},
		{"lookalike", "https://www.google.com.hk.evil.invalid/search", "ordinary page", "", "", 200, true},
		{"http-hk", "http://www.google.com.hk/search", "ordinary page", "", "", 200, true},
		{"other-path", "https://www.google.com.hk/accounts", "ordinary page", "", "", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r := single(t, googleSearchCaptcha(), func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || req.URL.String() != "https://www.google.com/search?q=cats" {
					t.Fatal("extra/cross-product request", req.URL)
				}
				out := response(req, tc.status, tc.body, nil)
				copy := req.Clone(req.Context())
				copy.URL, _ = req.URL.Parse(tc.final)
				out.Request = copy
				return out, nil
			})
			if calls != 1 || r.Value != tc.value || r.Region != tc.region || (r.Err != nil) != tc.fail {
				t.Fatalf("%+v calls=%d", r, calls)
			}
			if tc.region == "CN" && (!strings.Contains(r.Detail, "not IP geolocation") || !strings.Contains(r.Detail, "routing")) {
				t.Fatal(r.Detail)
			}
			if tc.name == "hk-no-captcha" && !strings.Contains(r.Detail, "ordinary Google access available") {
				t.Fatal(r.Detail)
			}
		})
	}
}

func TestGoogleSearchRedirectChainRequiresValidatedFinalResponse(t *testing.T) {
	for _, mode := range []string{"hk-final", "hk-middle", "middle-marker-only", "final-403", "final-500", "timeout", "incomplete", "loop", "untrusted-hop", "non-search-hk-hop", "non-search-com-hop", "wrong-port", "userinfo"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			env := environment(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 || mode == "loop" {
					location := "https://www.google.com.hk/search?q=cats"
					if mode == "middle-marker-only" {
						location = "https://www.google.com/search?final=1"
					}
					if mode == "untrusted-hop" {
						location = "https://www.google.com.hk.evil.invalid/search"
					}
					switch mode {
					case "non-search-hk-hop":
						location = "https://www.google.com.hk/accounts"
					case "non-search-com-hop":
						location = "https://www.google.com/maps"
					case "wrong-port":
						location = "https://www.google.com.hk:444/search"
					case "userinfo":
						location = "https://user@www.google.com.hk/search"
					}
					return response(req, 302, "unusual traffic from", http.Header{"Location": {location}}), nil
				}
				if mode == "hk-middle" && calls == 2 {
					return response(req, 302, "unusual traffic from", http.Header{"Location": {"https://www.google.com/search?final=1"}}), nil
				}
				if mode == "timeout" {
					return nil, context.DeadlineExceeded
				}
				status := 200
				if mode == "final-403" {
					status = 403
				} else if mode == "final-500" {
					status = 500
				}
				out := response(req, status, "ordinary page", nil)
				if mode == "incomplete" {
					out.ContentLength = 900
				}
				return out, nil
			})
			previous := env.Stack.HTTP(0).CheckRedirect
			redirectCalls := 0
			env.Stack.HTTP(0).CheckRedirect = func(req *http.Request, via []*http.Request) error {
				redirectCalls++
				return previous(req, via)
			}
			got := Run(context.Background(), env, []Check{googleSearchCaptcha()}, 1)[0]
			success := mode == "hk-final" || mode == "hk-middle" || mode == "middle-marker-only"
			if (got.Err == nil) != success || !success && (got.Value != "" || got.Region != "") {
				t.Fatal(mode, got)
			}
			if success {
				want, region := yes, "CN"
				if mode == "middle-marker-only" {
					want, region = no, ""
				}
				if got.Value != want || got.Region != region {
					t.Fatal("intermediate body or cross-product evidence used", got)
				}
			}
			if redirectCalls == 0 {
				t.Fatal("original redirect guard was bypassed")
			}
			// The shared client must retain its original redirect policy.
			external, _ := http.NewRequest(http.MethodGet, "https://unrelated.invalid/", nil)
			if err := env.Stack.HTTP(0).CheckRedirect(external, nil); err != nil {
				t.Fatal("Google probe changed the shared client", err)
			}
			env.Stack.HTTP(0).Transport = tripFunc(func(req *http.Request) (*http.Response, error) {
				return response(req, 302, "redirect", http.Header{"Location": {"https://www.google.com.hk/search"}}), nil
			})
			env.Stack.HTTP(0).CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("sentinel") }
			if _, _, err := googleSearchResponse(context.Background(), env.Stack, netx.V4); err == nil || !strings.Contains(err.Error(), "sentinel") {
				t.Fatal("shared redirect guard not preserved", err)
			}
		})
	}
}
