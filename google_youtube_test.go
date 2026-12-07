package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"serviceunlock/internal/geo"
)

func TestGoogleSearchConclusionIsIndependentOfYouTubeInEveryOutput(t *testing.T) {
	for _, tc := range []struct {
		name, value, region, detail string
		err                         error
	}{
		{"hk-convention", "yes", "CN", "Google Search .hk redirect; ordinary Google access available; CN is a routing convention, not IP geolocation", nil},
		{"ordinary-country-unknown", "no", "", "Google Search ordinary access available; no reliable Search country evidence", nil},
		{"search-failure", "", "", "Google Search check inconclusive", errors.New("Search timeout")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := measurements{Services: []geo.Result{{Check: geo.Check{ID: "google_captcha", Name: "Google", Kind: geo.KindBlocked}, Value: tc.value, Region: tc.region, Err: tc.err, Detail: tc.detail}}}
			// Even an obsolete caller supplying CN cannot rewrite Search or erase errors.
			geo.ApplyYouTubeCountry(m.Services, geo.YouTubeCountryEvidence{Region: "CN", Source: "https://www.youtube.com/premium countryCode"})
			run := func(context.Context, time.Duration, int) (measurements, error) { return m, nil }
			for _, args := range [][]string{nil, {"--json"}, {"--machine"}} {
				out := new(bytes.Buffer)
				wantCode := 0
				if tc.err != nil {
					wantCode = 1
				}
				if code := runCLI(context.Background(), args, out, new(bytes.Buffer), run); code != wantCode {
					t.Fatal(code, out.String())
				}
				checkTerminal := func(terminal string) {
					if !strings.Contains(terminal, "Google") {
						t.Fatal(terminal)
					}
					if tc.region == "CN" && (!strings.Contains(terminal, "No") || !strings.Contains(terminal, "CN")) {
						t.Fatal(terminal)
					}
				}
				if len(args) == 0 {
					checkTerminal(out.String())
					continue
				}
				var got report
				if args[0] == "--machine" {
					var envelope struct {
						Report   report `json:"report"`
						Terminal string `json:"terminal"`
					}
					if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
						t.Fatal(err)
					}
					got = envelope.Report
					checkTerminal(envelope.Terminal)
				} else if err := json.Unmarshal(out.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if len(got.Services) != 1 {
					t.Fatal(out.String())
				}
				r := got.Services[0]
				if r.Type != "blocked" || r.Detail != tc.detail || tc.region == "" && r.Region != nil || tc.region != "" && (r.Region == nil || *r.Region != tc.region) {
					t.Fatal(r)
				}
				if tc.err != nil {
					if r.Status != "error" || r.Value != nil || r.Error == nil || *r.Error != tc.err.Error() {
						t.Fatal("Search failure became an observation", r)
					}
				} else if r.Status != "observed" || r.Value == nil || *r.Value != tc.value || r.Error != nil {
					t.Fatal(r)
				}
			}
		})
	}
}
