package access

import (
	"context"
	"errors"
	"io"
	"net/http"
	"serviceunlock/internal/netx"
	"strings"
	"testing"
	"time"
)

type metadataTrip func(*http.Request) (*http.Response, error)

func (f metadataTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestAccessAuxiliaryPreservesEveryPrimaryField(t *testing.T) {
	for _, state := range []State{StateAvailable, StateBlocked, StateRestricted, StateError} {
		for _, fail := range []bool{false, true} {
			env := testEnv(t)
			sentinel := errors.New("primary sentinel")
			env.Stack.HTTP(0).Transport = metadataTrip(func(r *http.Request) (*http.Response, error) {
				time.Sleep(30 * time.Millisecond)
				if fail {
					return nil, errors.New("private aux failure")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"derived_fields":{"country":"JP"}}`)), ContentLength: -1, Request: r}, nil
			})
			c := Check{ID: "chatgpt_web", Name: "ChatGPT (web)", Run: func(context.Context, Env) Result {
				return Result{State: state, Detail: "primary detail", Err: sentinel, RTT: 17 * time.Millisecond}
			}}
			r := Run(context.Background(), env.Stack, 0, []Check{c}, 4)[0]
			if r.State != state || r.Detail != "primary detail" || r.Err != sentinel || r.RTT != 17*time.Millisecond || r.CheckedAt.IsZero() || fail && r.Region != "" || !fail && r.Region != "JP" {
				t.Fatal(r, fail)
			}
		}
	}
}
func TestExistingPrimaryRegionNotOverwrittenOrRequeried(t *testing.T) {
	env := testEnv(t)
	env.Stack.HTTP(0).Transport = metadataTrip(func(r *http.Request) (*http.Response, error) {
		t.Fatal("existing country requeried", r.URL)
		return nil, nil
	})
	for _, id := range []string{"chatgpt_web", "youtube_premium_access", "tiktok_access", "netflix_access", "claude_access", "gemini_access"} {
		c := Check{ID: id, Run: func(context.Context, Env) Result {
			return Result{State: StateAvailable, Region: "SG", RTT: time.Millisecond}
		}}
		r := Run(context.Background(), env.Stack, 0, []Check{c}, 4)[0]
		if r.Region != "SG" {
			t.Fatal(r)
		}
	}
}
func TestYouTubeReusesPrimaryCountryButNeverChangesPremiumVerdict(t *testing.T) {
	for _, tc := range []struct {
		body  string
		state State
	}{{`ytcfg.set({}); ad-free "countryCode":"JP"`, StateAvailable}, {`ytcfg.set({}); YouTube Premium is not available in your country "countryCode":"JP"`, StateBlocked}, {`ytcfg.set({}); no conclusive wording "countryCode":"JP"`, StateError}} {
		env := testEnv(t)
		calls := 0
		env.Stack.HTTP(0).Transport = metadataTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://www.youtube.com/premium" {
				t.Fatal("unnecessary auxiliary request", r.URL)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body)), ContentLength: -1, Request: r}, nil
		})
		r := Run(context.Background(), env.Stack, 0, []Check{youTubePremium()}, 4)[0]
		if calls != 1 || r.Region != "JP" || r.State != tc.state {
			t.Fatal(r, calls)
		}
	}
}

func TestMeasuredPrimaryRTTDoesNotIncludeMetadataWait(t *testing.T) {
	env := testEnv(t)
	env.Stack.HTTP(0).Transport = metadataTrip(func(r *http.Request) (*http.Response, error) {
		time.Sleep(45 * time.Millisecond)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"derived_fields":{"country":"JP"}}`)), ContentLength: -1, Request: r}, nil
	})
	start := time.Now()
	c := Check{ID: "chatgpt_web", Run: func(context.Context, Env) Result { return Result{State: StateAvailable} }}
	r := Run(context.Background(), env.Stack, 0, []Check{c}, 4)[0]
	if r.RTT >= 30*time.Millisecond || r.Region != "JP" || time.Since(start) < 45*time.Millisecond || r.State != StateAvailable || r.Err != nil {
		t.Fatal(r)
	}
}

func TestAuxiliaryOwnTimeoutCannotMakePrimaryError(t *testing.T) {
	stack, _ := netx.New(context.Background(), netx.Options{Timeout: 25 * time.Millisecond})
	defer stack.Close()
	stack.HTTP(0).Transport = metadataTrip(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })
	c := Check{ID: "chatgpt_web", Run: func(context.Context, Env) Result {
		return Result{State: StateAvailable, Detail: "primary success", RTT: time.Millisecond}
	}}
	r := Run(context.Background(), stack, 0, []Check{c}, 4)[0]
	if r.State != StateAvailable || r.Err != nil || r.Detail != "primary success" || r.RTT != time.Millisecond || r.Region != "" {
		t.Fatal("aux timeout changed primary", r)
	}
}
func TestPremiumNeverUsesHomepageOrUSClientDefaults(t *testing.T) {
	const offer = `ytcfg.set({}); ad-free`
	const defaults = `ytcfg.set({"INNERTUBE_CONTEXT_GL":"US","contentRegion":"US"});`
	const refusal = "YouTube Premium is not available in your country"
	for _, tc := range []struct {
		name, body, final, region string
		status                    int
		state                     State
	}{
		{"own-country", offer + ` "countryCode":"JP"`, "", "JP", 200, StateAvailable},
		{"own-cn-country", offer + ` "countryCode":"CN"`, "", "CN", 200, StateAvailable},
		{"offer-no-country", offer, "", "", 200, StateAvailable},
		{"offer-with-defaults", offer + defaults, "", "", 200, StateAvailable},
		{"defaults-alone", defaults, "", "", 200, StateError},
		{"offer-copy-with-defaults", "ad-free " + defaults, "", "", 200, StateAvailable},
		{"legacy-offer-without-country", "ad-free", "", "", 200, StateAvailable},
		{"refusal-beats-marketing-defaults", refusal + offer + defaults, "", "", 200, StateBlocked},
		{"refusal-country", refusal + ` ytcfg.set({"countryCode":"JP"});`, "", "JP", 200, StateBlocked},
		{"refusal-403", refusal + ` ytcfg.set({"countryCode":"JP"});`, "", "JP", 403, StateBlocked},
		{"refusal-country-conflict", refusal + ` ytcfg.set({}); "countryCode":"US" "countryCode":"CN"`, "", "", 200, StateBlocked},
		{"refusal-no-country", refusal, "", "", 200, StateBlocked},
		{"cn-link-not-country", offer + " www.google.cn", "", "", 200, StateAvailable},
		{"challenge", offer + ` g-recaptcha "countryCode":"CN"`, "", "", 200, StateError},
		{"http500", refusal + offer + defaults, "", "", 500, StateError},
		{"bare403", offer + defaults, "", "", 403, StateError},
		{"homepage-not-premium", offer + ` "countryCode":"US"`, "https://www.youtube.com/", "", 200, StateError},
		{"wrong-origin", offer + ` "countryCode":"US"`, "https://evil.invalid/premium", "", 200, StateError},
		{"consent", offer + ` "countryCode":"US"`, "https://consent.youtube.com/", "", 200, StateError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := testEnv(t)
			calls := 0
			env.Stack.HTTP(0).Transport = metadataTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != "https://www.youtube.com/premium" || calls != 1 {
					t.Fatal("homepage/cross-product/extra request", r.URL, calls)
				}
				return reply(r, tc.status, tc.body, tc.final), nil
			})
			got := Run(context.Background(), env.Stack, 0, []Check{youTubePremium()}, 4)[0]
			if calls != 1 || got.Region != tc.region || got.YouTubeCountry.Region != tc.region || got.State != tc.state {
				t.Fatal(got, calls)
			}
		})
	}
}
