package geo

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"serviceunlock/internal/netx"
)

func TestPremiumCountryUsesOnlyOwnExplicitEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, body, region string
		problem            bool
	}{
		{"cn", `ytcfg.set({"countryCode":"CN"});`, "CN", false},
		{"jp", `ytcfg.set({"countryCode":"JP"});`, "JP", false},
		{"us-explicit", `ytcfg.set({"countryCode":"US"});`, "US", false},
		{"us-default-only", `ytcfg.set({"INNERTUBE_CONTEXT_GL":"US","contentRegion":"US"});`, "", false},
		{"cn-context-only", `ytcfg.set({"INNERTUBE_CONTEXT_GL":"CN","contentRegion":"CN"});`, "", false},
		{"default-not-country", `ytcfg.set({"countryCode":"JP","INNERTUBE_CONTEXT_GL":"US","contentRegion":"US"});`, "JP", false},
		{"google-cn-link", `ytcfg.set({}); www.google.cn`, "", false},
		{"country-conflict", `ytcfg.set({}); "countryCode":"CN" "countryCode":"US"`, "", true},
		{"unknown", `ytcfg.set({"countryCode":"ZZ"});`, "", true},
		{"wrong-type", `ytcfg.set({"countryCode":42});`, "", true},
		{"no-document", `"countryCode":"JP"`, "", true},
		{"challenge", `ytcfg.set({}); g-recaptcha "countryCode":"CN"`, "", true},
		{"consent", `ytcfg.set({}); <title>Before you continue</title> "countryCode":"CN"`, "", true},
		{"error", `ytcfg.set({}); <title>Error</title> "countryCode":"CN"`, "", true},
		{"missing", `ytcfg.set({}); ad-free`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &netx.Response{Status: 200, Body: []byte(tc.body), FinalURL: "https://www.youtube.com/premium", Header: http.Header{}}
			got := YouTubeCountry(r, "https://www.youtube.com/premium")
			if got.Region != tc.region || (got.Problem != "") != tc.problem || tc.region != "" && got.Source == "" {
				t.Fatal(got)
			}
		})
	}
	for _, final := range []string{"https://www.youtube.com/", "https://consent.youtube.com/", "https://www.youtube.com/sorry/", "http://www.youtube.com/premium", "https://evil.invalid/"} {
		got := YouTubeCountry(&netx.Response{Status: 200, Body: []byte(`ytcfg.set({"countryCode":"CN"});`), FinalURL: final}, "https://www.youtube.com/premium")
		if got.Region != "" || got.Problem == "" {
			t.Fatal(final, got)
		}
	}
	home := YouTubeCountry(&netx.Response{Status: 200, Body: []byte(`ytcfg.set({"countryCode":"CN"});`), FinalURL: "https://www.youtube.com/"}, "https://www.youtube.com")
	if home.Region != "" || home.Problem == "" {
		t.Fatal("homepage reused for Premium", home)
	}
}

func TestObsoleteYouTubeMergeCannotChangeGoogleObservation(t *testing.T) {
	sentinel := errors.New("Search timeout diagnostic")
	for _, country := range []string{"CN", "JP", ""} {
		for _, raw := range []string{"yes", "no", ""} {
			err := error(nil)
			if raw == "" {
				err = sentinel
			}
			results := []Result{
				{Check: Check{ID: "google_captcha", Kind: KindBlocked}, Value: raw, Err: err, Detail: "Search observation", Region: "CN", CheckedAt: time.Unix(100, 0), RTT: time.Millisecond},
				{Check: Check{ID: "spotify_signup"}, Value: "no", Err: sentinel, Detail: "other", Region: "DE"},
			}
			before := append([]Result(nil), results...)
			ApplyYouTubeCountry(results, YouTubeCountryEvidence{Region: country, Source: "https://www.youtube.com/premium countryCode"})
			if !reflect.DeepEqual(results, before) {
				t.Fatal("YouTube changed Search", results, before)
			}
		}
	}
	if got := YouTubeMetadata(context.Background(), nil, 0); got.Region != "" || got.Problem == "" {
		t.Fatal("obsolete homepage API must not query or infer", got)
	}
}
