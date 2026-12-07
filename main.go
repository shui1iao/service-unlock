// Original Service Unlock v0.4.3 portions: MIT; Copyright (c) 2026 Remnawave.
// Modified 2026-10-18: unified RRC-derived extra integration, AGPL-3.0-only.
// Original geocheck v0.3.0 and additional provenance: see LICENSE/NOTICE.md.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"serviceunlock/internal/access"
	"serviceunlock/internal/ai"
	"serviceunlock/internal/extra"
	"serviceunlock/internal/geo"
	"serviceunlock/internal/netx"
	"serviceunlock/internal/render"
)

//go:embed LICENSE
var distributionNotice string

//go:embed LICENSES/MIT.txt
var originalMITLicense string

//go:embed LICENSES/AGPL-3.0.txt
var extraAGPLLicense string
var licenseText = distributionNotice + "\n" + originalMITLicense + "\n" + extraAGPLLicense

const help = `Service Unlock v0.5.13 — 22 core checks + global 6 + selected region
  --region auto|global|tw|hk|jp|na|sa|eu|oc|kr|sea|af (default auto)
               Auto detects exit country on the extra family's direct HTTPS path;
               explicit global/group skips detection. Failure/unmapped -> global.
  Interactive terminal with no flags: choose IPv4, IPv6 or both.
  --family auto|4|6    Default auto: report each routed family separately (IPv4, IPv6).
  --source-ip IP       Bind every check to this local IP (e.g. a secondary IPv4).
  --extra-family       Compatibility spelling of --family; no longer extra-only.
  --machine    One JSON + ANSI envelope from the same measurement
Usage: service-unlock [--json] [--timeout SECONDS] [--workers N]
  --json       Output JSON only; error means inconclusive, not blocked
  --timeout N  Total budget per HTTP request in seconds, default 6
               Includes redirects and response body
  --workers N  Bounded concurrency from 1 to 8, default 4
  --help       Show help without running checks
  --license    Show bundled licenses without running checks
Running checks contacts real services; no Node/Python/Go runtime is needed.
`

type item struct {
	ID        string  `json:"id"`
	Platform  string  `json:"platform"`
	Name      string  `json:"name"`
	Status    string  `json:"status"`
	Detail    string  `json:"detail"`
	Region    *string `json:"region"`
	Error     *string `json:"error"`
	CheckedAt string  `json:"checked_at"`
	ElapsedMS float64 `json:"elapsed_ms"`
}
type report struct {
	SchemaVersion int               `json:"schema_version"`
	Source        map[string]string `json:"source"`
	GeneratedAt   string            `json:"generated_at"`
	Network       networkInfo       `json:"network"`
	Results       []item            `json:"results"`
	Services      []serviceItem     `json:"services"`
	AIEndpoints   []endpointItem    `json:"ai_endpoints"`
	ExtraChecks   []extra.Result    `json:"extra_checks"`
	Selection     *selection        `json:"selection"`
}
type networkInfo struct {
	SourceIP       string             `json:"source_ip,omitempty"`
	Unavailable    []routeUnavailable `json:"unavailable_families,omitempty"`
	Mode           string             `json:"mode"`
	AddressFamily  string             `json:"address_family"`
	TimeoutSeconds float64            `json:"timeout_seconds"`
	TimeoutScope   string             `json:"timeout_scope"`
	Workers        int                `json:"workers"`
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func makeReport(results []access.Result, timeout float64, workers int) report {
	r := report{SchemaVersion: 1, GeneratedAt: utc(time.Now()),
		Source: map[string]string{"repository": "https://github.com/remnawave/geocheck", "tag": "v0.3.0",
			"commit": "50e084bb3ed34b55fc6839fe0dc4bafd9fe275fc", "port": "Go v0.4.0 standalone three-group extraction with conservative error handling"},
		Network: networkInfo{Mode: "direct", AddressFamily: "system-selected", TimeoutSeconds: timeout, TimeoutScope: "request including redirects and body", Workers: workers},
		Results: make([]item, 0, len(results)),
	}
	for _, res := range results {
		platform := res.Check.Name
		if res.Check.ID == "chatgpt_web" {
			platform = "ChatGPT"
		}
		out := item{ID: res.Check.ID, Platform: platform, Name: res.Check.Name, Status: res.State.String(), Detail: res.Detail,
			CheckedAt: utc(res.CheckedAt), ElapsedMS: math.Round(float64(res.RTT)/float64(time.Millisecond)*1000) / 1000}
		if res.Region != "" {
			region := res.Region
			out.Region = &region
		}
		if res.State == access.StateError {
			message := res.Detail
			if res.Err != nil {
				message = res.Err.Error()
			}
			if message == "" {
				message = "could not reach a conclusion"
			}
			out.Error = &message
		}
		r.Results = append(r.Results, out)
	}
	return r
}

type measurements struct {
	Access    []access.Result
	Services  []geo.Result
	AI        []ai.Result
	Extra     []extra.Result
	Selection *selection
}
type runner func(context.Context, time.Duration, int) (measurements, error)

func realRun(ctx context.Context, timeout time.Duration, workers int) (measurements, error) {
	path, ok := ctx.Value(routeKey{}).(route)
	if !ok || path.IP == nil {
		return measurements{}, fmt.Errorf("missing bound source IP")
	}
	stack, err := netx.New(ctx, netx.Options{Timeout: timeout, SourceIP: path.IP})
	if err != nil {
		return measurements{}, err
	}
	defer stack.Close()
	client, err := extra.NewClientWithSource(path.Family, timeout, path.IP)
	if err != nil {
		return measurements{}, err
	}
	defer client.Close()
	return runWithClients(ctx, workers, stack, client, nil)
}

// Groups run consecutively through the same direct stack. This preserves the
// existing access path and makes --workers a GLOBAL bound, not a per-group multiplier.
func runGroups(ctx context.Context, stack *netx.Stack, workers int) (measurements, error) {
	m := measurements{Access: access.Run(ctx, stack, 0, access.Checks(), workers)}
	if ctx.Err() != nil {
		return m, ctx.Err()
	}
	m.Services = geo.Run(ctx, &geo.Env{Stack: stack}, geo.ServiceChecks(), workers)
	if ctx.Err() != nil {
		return m, ctx.Err()
	}
	m.AI = ai.Run(ctx, stack, 0, ai.Checks(), workers)
	return m, ctx.Err()
}

func runCLIWithRoutes(ctx context.Context, args []string, stdout, stderr io.Writer, run runner, resolve routeResolver) int {
	flags := flag.NewFlagSet("service-unlock", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	asJSON := flags.Bool("json", false, "JSON")
	machine := flags.Bool("machine", false, "same-measurement JSON + ANSI envelope")
	region := flags.String("region", "auto", "auto exit country or explicit global/region override")
	family := flags.String("family", "auto", "whole report: auto, 4, 6")
	legacy := flags.String("extra-family", "auto", "compatibility spelling for --family")
	source := flags.String("source-ip", "", "local IP address for every check")
	showLicense := flags.Bool("license", false, "show MIT license")
	timeout := flags.Float64("timeout", 6, "per-request timeout seconds")
	workers := flags.Int("workers", 4, "concurrency")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, help)
			return 0
		}
		fmt.Fprintln(stderr, "Invalid arguments:", err)
		return 2
	}
	if flags.NArg() != 0 || math.IsNaN(*timeout) || math.IsInf(*timeout, 0) || *timeout <= 0 || *timeout > 2147483.647 || *workers < 1 || *workers > 8 {
		fmt.Fprintln(stderr, "Invalid arguments: timeout must be in (0,2147483.647] seconds, workers must be 1-8, and positional arguments are not allowed")
		return 2
	}
	if *showLicense {
		fmt.Fprint(stdout, licenseText, render.ThirdPartyLicenses)
		return 0
	}
	seen := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["extra-family"] {
		if seen["family"] && *family != *legacy {
			fmt.Fprintln(stderr, "Conflicting family options")
			return 2
		}
		*family = *legacy
	}
	var ip net.IP
	if seen["source-ip"] {
		ip = net.ParseIP(*source)
		if ip == nil || (*family != "auto" && *family != strconv.Itoa(ipFamily(ip))) {
			fmt.Fprintln(stderr, "Invalid source IP or conflicting address family")
			return 2
		}
	}
	_, regionErr := extra.Selected(*region)
	if (*region != "auto" && regionErr != nil) || (*family != "auto" && *family != "4" && *family != "6") || (*machine && *asJSON) {
		fmt.Fprintln(stderr, "Invalid region, extra-family or conflicting output flags")
		return 2
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "Checks interrupted")
		return 130
	}
	plan, err := resolve(*family, ip)
	if err != nil {
		fmt.Fprintln(stderr, "Source selection failed:", err)
		return 1
	}
	if len(plan.Routes) == 0 {
		fmt.Fprintln(stderr, "No source address to test")
		return 1
	}
	rows, code, err := measureRoutes(ctx, plan, extraOptions{*region, *family}, *timeout, *workers, run)
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "Checks interrupted")
		return 130
	}
	if err != nil {
		fmt.Fprintln(stderr, "Check execution failed:", err)
		return code
	}
	if err := outputRoutes(stdout, rows, *machine, *asJSON); err != nil {
		fmt.Fprintln(stderr, "Output failed:", err)
		return 1
	}
	return code
}
func measurementExit(results measurements) int {
	for _, result := range results.Extra {
		if result.Status == "error" {
			return 1
		}
	}
	for _, r := range results.Access {
		if r.State == access.StateError {
			return 1
		}
	}
	for _, r := range results.Services {
		if r.Err != nil {
			return 1
		}
	}
	for _, r := range results.AI {
		if r.State == ai.StateError {
			return 1
		}
	}
	return 0
}
func main() {
	args := os.Args[1:]
	if len(args) == 0 && term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) {
		family, err := chooseFamily(os.Stdin, os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "No family selected; no checks started.")
			os.Exit(1)
		}
		args = []string{"--family", family}
	}
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	var interrupted atomic.Int32
	go func() {
		select {
		case sig := <-signals:
			interrupted.Store(int32(128 + int(sig.(syscall.Signal))))
			cancel()
		case <-ctx.Done():
		}
	}()
	code := runCLIWithRoutes(ctx, args, os.Stdout, os.Stderr, realRun, systemRoutes)
	cancel()
	signal.Stop(signals)
	if value := interrupted.Load(); value != 0 {
		code = int(value)
	}
	os.Exit(code)
}
