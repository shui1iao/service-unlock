package geo

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"serviceunlock/internal/netx"
)

var reGoogleBlocked = regexp.MustCompile(`(?i)unusual traffic from|is blocked|unaddressed abuse`)

// A .hk hop in this Search request is the agreed 送中 classification, not an
// assertion that the IP is physically located in China. Keep the legacy ID and
// KindBlocked encoding: yes displays No, including this classification.
func googleSearchCaptcha() Check {
	return Check{
		ID: "google_captcha", Name: "Google", Group: GroupServices, Kind: KindBlocked,
		runWithRegion: func(ctx context.Context, env *Env, f netx.Family) (string, string, error) {
			resp, hk, err := googleSearchResponse(ctx, env.Stack, f)
			fail := func(err error) (string, string, error) {
				detail := "Google Search check inconclusive; no access or country conclusion"
				if hk {
					detail += "; .hk redirect observed, but the final response was not validated"
				}
				env.note("google_captcha", detail)
				return "", "", err
			}
			if err != nil {
				return fail(err)
			}
			final, err := url.Parse(resp.FinalURL)
			if err != nil || !googleSearchDestination(final) {
				return fail(fmt.Errorf("untrusted Google Search destination"))
			}
			hk = hk || googleHK(final)
			if problem := googleSearchProblem(resp); problem != "" {
				return fail(fmt.Errorf("%s", problem))
			}
			blocked := reGoogleBlocked.MatchString(resp.Text())
			if strings.HasPrefix(final.Path, "/sorry/") || final.Path == "/sorry" {
				blocked = blocked || strings.Contains(strings.ToLower(resp.Text()), "g-recaptcha")
				if !blocked {
					return fail(fmt.Errorf("Google sorry page without a captcha/block marker"))
				}
			} else if final.Path != "" && final.Path != "/" && final.Path != "/search" && final.Path != "/webhp" {
				return fail(fmt.Errorf("unexpected Google Search destination path"))
			}
			if !resp.OK() && !blocked {
				return fail(fmt.Errorf("HTTP 403 without captcha/block marker"))
			}
			if hk {
				detail := "Google Search redirected through google.com.hk/www.google.com.hk; 送中(CN) by agreed .hk routing convention, not IP geolocation; final host " + final.Hostname()
				if blocked {
					detail += "; final response also contains a captcha/block marker"
				} else {
					detail += "; ordinary Google access available, no captcha/block marker; legacy display No|CN is the routing classification"
				}
				env.note("google_captcha", detail)
				return yes, "CN", nil
			}
			if blocked {
				env.note("google_captcha", "Google Search final response contains a captcha/block marker; no reliable Search country evidence")
				return yes, "", nil
			}
			env.note("google_captcha", "Google Search ordinary access available; captcha/block marker not observed; no reliable Search country evidence")
			return no, "", nil
		},
	}
}

func googleSearchDestination(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return false
	}
	// Every redirect hop must remain part of Search, not accounts/maps or a
	// different Google product which happens to use an official .hk host.
	if u.Path != "" && u.Path != "/" && u.Path != "/search" && u.Path != "/webhp" && u.Path != "/sorry" && !strings.HasPrefix(u.Path, "/sorry/") {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "google.com", "www.google.com", "google.com.hk", "www.google.com.hk":
		return true
	}
	return false
}

func googleHK(u *url.URL) bool {
	return u != nil && (strings.EqualFold(u.Hostname(), "google.com.hk") || strings.EqualFold(u.Hostname(), "www.google.com.hk"))
}

// netx exposes only the FINAL response. Clone the client for this single probe
// to observe redirect destinations without mutating the shared client (Music,
// Gemini, etc.). Reuse netx's body limits, decoding and incomplete-response
// checks. The clone borrows the existing transport; it must not close it.
func googleSearchResponse(ctx context.Context, shared *netx.Stack, f netx.Family) (*netx.Response, bool, error) {
	probe, err := netx.New(ctx, netx.Options{Timeout: shared.Timeout()})
	if err != nil {
		return nil, false, err
	}
	probe.Close() // Only the unused, newly allocated transport.
	client := probe.HTTP(f)
	*client = *shared.HTTP(f)
	previous := client.CheckRedirect
	hk := false
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if previous != nil {
			if err := previous(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if !googleSearchDestination(req.URL) {
			return fmt.Errorf("untrusted Google Search redirect destination")
		}
		hk = hk || googleHK(req.URL)
		return nil
	}
	resp, err := probe.Do(ctx, f, netx.Request{
		URL:     "https://www.google.com/search?q=cats",
		Headers: map[string]string{"Accept-Language": "en-US,en;q=0.9"},
	})
	return resp, hk, err
}

func googleSearchProblem(resp *netx.Response) string {
	if resp == nil {
		return "missing Google Search response"
	}
	if !resp.OK() && resp.Status != http.StatusForbidden {
		return fmt.Sprintf("unexpected HTTP %d", resp.Status)
	}
	lower := strings.ToLower(resp.Text())
	if strings.TrimSpace(lower) == "" {
		return "empty response; no Google Search evidence"
	}
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Cf-Mitigated")), "challenge") {
		return "challenged before reaching Google Search"
	}
	for _, marker := range []string{"cf_chl_opt", "_cf_chl", "just a moment", "cf-browser-verification", "enable javascript and cookies to continue", "<title>before you continue"} {
		if strings.Contains(lower, marker) {
			return "challenge or consent page; Google Search not tested"
		}
	}
	return ""
}
