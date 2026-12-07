package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"serviceunlock/internal/extra"
	"serviceunlock/internal/geo"
)

// Existing single-report fixtures represent one offline IPv4 interface; never consult the test host's routing table.
func runCLI(ctx context.Context, args []string, out, stderr io.Writer, run runner) int {
	return runCLIWithRoutes(ctx, args, out, stderr, run, func(mode string, ip net.IP) (routePlan, error) {
		f := 4
		if mode == "6" {
			f = 6
		}
		if ip == nil {
			ip = net.ParseIP("192.0.2.10")
			if f == 6 {
				ip = net.ParseIP("2001:db8::10")
			}
		}
		return routePlan{Routes: []route{{ipFamily(ip), ip}}}, nil
	})
}
func writeMachine(w io.Writer, r report, m measurements, d time.Duration) error {
	return outputRoutes(w, []completedRoute{{r, m, d}}, true, false)
}

func TestBoundReportsNotCombined(t *testing.T) {
	ips := []net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("2001:db8::10")}
	resolve := func(_ string, _ net.IP) (routePlan, error) {
		return routePlan{Routes: []route{{4, ips[0]}, {6, ips[1]}}}, nil
	}
	var seen []string
	run := func(ctx context.Context, _ time.Duration, _ int) (measurements, error) {
		p := ctx.Value(routeKey{}).(route)
		seen = append(seen, p.IP.String())
		rows := fixtureResults()
		rows[1].Region = map[int]string{4: "CN", 6: "JP"}[p.Family]
		region := map[int]string{4: "CN", 6: "JP"}[p.Family]
		google := map[int]string{4: "yes", 6: "no"}[p.Family]
		return measurements{Access: rows,
			Services:  []geo.Result{{Check: geo.Check{ID: "google_captcha", Name: "Google", Kind: geo.KindBlocked}, Value: google, Region: map[int]string{4: "CN", 6: ""}[p.Family]}},
			Extra:     []extra.Result{{ID: "fixture", Status: "available", Region: &region}},
			Selection: &selection{Family: p.Family, Region: map[int]string{4: "global", 6: "jp"}[p.Family]},
		}, nil
	}
	var out, errout bytes.Buffer
	if code := runCLIWithRoutes(context.Background(), []string{"--machine"}, &out, &errout, run, resolve); code != 0 || len(seen) != 2 {
		t.Fatal(code, seen, errout.String())
	}
	var env struct {
		Report struct {
			Version int `json:"schema_version"`
			Reports []report
		}
		Terminal string
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Report.Version != 2 || len(env.Report.Reports) != 2 {
		t.Fatal(env.Report)
	}
	for i, r := range env.Report.Reports {
		if r.Network.SourceIP != ips[i].String() || r.Results[1].Region == nil || *r.Results[1].Region != []string{"CN", "JP"}[i] || !strings.Contains(env.Terminal, r.Network.SourceIP) {
			t.Fatal(r.Network, r.Results[1])
		}
		if r.Selection.Family != []int{4, 6}[i] || len(r.ExtraChecks) != 1 || (r.ExtraChecks[0].Region == nil || *r.ExtraChecks[0].Region != []string{"CN", "JP"}[i]) || len(r.Services) != 1 || r.Services[0].Value == nil || *r.Services[0].Value != []string{"yes", "no"}[i] {
			t.Fatal("core/extra/Google mixed across source reports", r)
		}
	}
}
func TestRejectWrongFamilyForSource(t *testing.T) {
	never := func(context.Context, time.Duration, int) (measurements, error) {
		t.Fatal("invalid source reached probes")
		return measurements{}, nil
	}
	if n := runCLI(context.Background(), []string{"--source-ip", "192.0.2.11", "--family", "6"}, io.Discard, io.Discard, never); n != 2 {
		t.Fatal(n)
	}
}

func TestCLISingleFamilyAndExplicitSource(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		family, ip string
	}{
		{[]string{"--family", "4"}, "4", "192.0.2.10"},
		{[]string{"--family", "6"}, "6", "2001:db8::10"},
		{[]string{"--extra-family", "6"}, "6", "2001:db8::10"},
		{[]string{"--source-ip", "192.0.2.132"}, "auto", "192.0.2.132"},
		{[]string{"--source-ip", "2001:db8::132", "--family", "6"}, "6", "2001:db8::132"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var out, errout bytes.Buffer
			calls := 0
			resolver := func(mode string, source net.IP) (routePlan, error) {
				if mode != tc.family {
					t.Fatal("resolver family", mode, tc.family)
				}
				if strings.Contains(strings.Join(tc.args, " "), "--source-ip") && (source == nil || source.String() != tc.ip) {
					t.Fatal("explicit source lost", source)
				}
				ip := net.ParseIP(tc.ip)
				return routePlan{Routes: []route{{ipFamily(ip), ip}}}, nil
			}
			run := func(ctx context.Context, _ time.Duration, _ int) (measurements, error) {
				calls++
				p := ctx.Value(routeKey{}).(route)
				if p.IP.String() != tc.ip {
					t.Fatal(p)
				}
				return measurements{Access: fixtureResults()}, nil
			}
			args := append(append([]string{}, tc.args...), "--json")
			if code := runCLIWithRoutes(context.Background(), args, &out, &errout, run, resolver); code != 0 || calls != 1 {
				t.Fatal(code, calls, errout.String())
			}
			var r report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			if r.SchemaVersion != 1 || r.Network.SourceIP != tc.ip || r.Network.AddressFamily != map[bool]string{true: "IPv4", false: "IPv6"}[net.ParseIP(tc.ip).To4() != nil] {
				t.Fatal(r.Network)
			}
		})
	}
}
