package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"serviceunlock/internal/netx"
	"serviceunlock/internal/render"
	"strconv"
	"time"
)

type route struct {
	Family int
	IP     net.IP
}
type routeKey struct{}
type routeUnavailable struct {
	Family string `json:"address_family"`
	Reason string `json:"reason"`
}
type routePlan struct {
	Routes  []route
	Missing []routeUnavailable
}
type routeResolver func(string, net.IP) (routePlan, error)

func ipFamily(ip net.IP) int {
	if ip.To4() != nil {
		return 4
	}
	return 6
}
func systemRoutes(mode string, source net.IP) (routePlan, error) {
	var p routePlan
	if source != nil {
		if err := netx.ValidateSourceIP(source); err != nil {
			return p, err
		}
		f := ipFamily(source)
		p.Routes = []route{{f, source}}
		return p, nil
	}
	for _, f := range []int{4, 6} {
		if mode != "auto" && mode != strconv.Itoa(f) {
			continue
		}
		ip, err := netx.DefaultSourceIP(f)
		if err != nil {
			p.Missing = append(p.Missing, routeUnavailable{fmt.Sprintf("IPv%d", f), err.Error()})
			continue
		}
		p.Routes = append(p.Routes, route{f, ip})
	}
	if len(p.Routes) == 0 {
		return p, fmt.Errorf("no usable source address: %v", p.Missing)
	}
	return p, nil
}

type completedRoute struct {
	report  report
	data    measurements
	elapsed time.Duration
}

func measureRoutes(ctx context.Context, p routePlan, opts extraOptions, timeout float64, workers int, run runner) ([]completedRoute, int, error) {
	var completed []completedRoute
	code := 0
	for _, path := range p.Routes {
		if ctx.Err() != nil {
			return nil, 130, ctx.Err()
		}
		rc := context.WithValue(ctx, routeKey{}, path)
		rc = context.WithValue(rc, extraOptionsKey{}, opts)
		started := time.Now()
		m, err := run(rc, time.Duration(math.Ceil(timeout*1000))*time.Millisecond, workers)
		elapsed := time.Since(started)
		if ctx.Err() != nil {
			return nil, 130, ctx.Err()
		}
		if err != nil {
			if len(p.Routes) == 1 {
				return nil, 1, err
			}
			// A vanished address or setup failure must not erase another family's report.
			p.Missing = append(p.Missing, routeUnavailable{fmt.Sprintf("IPv%d", path.Family), fmt.Sprintf("source %s: %v", path.IP, err)})
			code = 1
			continue
		}
		r := makeCompleteReport(m, timeout, workers)
		r.Network.AddressFamily = fmt.Sprintf("IPv%d", path.Family)
		r.Network.SourceIP = path.IP.String()
		completed = append(completed, completedRoute{r, m, elapsed})
		if measurementExit(m) != 0 {
			code = 1
		}
	}
	if len(completed) == 0 {
		return nil, 1, fmt.Errorf("no completed source reports: %v", p.Missing)
	}
	for i := range completed {
		completed[i].report.Network.Unavailable = p.Missing
	}
	return completed, code, nil
}

func networkLabel(w io.Writer, n networkInfo) error {
	if n.SourceIP != "" {
		if _, err := fmt.Fprintf(w, "%s · source %s\n", n.AddressFamily, n.SourceIP); err != nil {
			return err
		}
	}
	for _, skip := range n.Unavailable {
		if _, err := fmt.Fprintf(w, "%s not tested: %s\n", skip.Family, skip.Reason); err != nil {
			return err
		}
	}
	return nil
}
func encodeValue(w io.Writer, v any, pretty bool) error {
	e := json.NewEncoder(w)
	if pretty {
		e.SetIndent("", "  ")
	}
	e.SetEscapeHTML(false)
	return e.Encode(v)
}
func outputRoutes(w io.Writer, rows []completedRoute, machine, asJSON bool) error {
	var payload any = rows[0].report
	if len(rows) > 1 {
		list := make([]report, 0, len(rows))
		for _, row := range rows {
			list = append(list, row.report)
		}
		payload = struct {
			Version int      `json:"schema_version"`
			Reports []report `json:"reports"`
		}{2, list}
	}
	if asJSON {
		return encodeValue(w, payload, true)
	}
	var ansiText string
	for i, row := range rows {
		if machine {
			s, err := machineTerminal(row.report, row.data, row.elapsed)
			if err != nil {
				return err
			}
			if i > 0 {
				ansiText += "\n"
			}
			ansiText += s
			continue
		}
		if i > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if err := networkLabel(w, row.report.Network); err != nil {
			return err
		}
		if notice := selectionNotice(row.report.Selection); notice != "" {
			if _, err := fmt.Fprintln(w, notice); err != nil {
				return err
			}
		}
		if err := render.WriteAccess(w, render.Report{Access: row.data.Access, Services: row.data.Services, AI: row.data.AI, Extra: row.data.Extra, Region: resolvedRegion(row.data.Selection), Duration: row.elapsed}); err != nil {
			return err
		}
	}
	if machine {
		return encodeValue(w, struct {
			Format   string `json:"format"`
			Report   any    `json:"report"`
			Terminal string `json:"terminal"`
		}{"guko-unified-v1", payload, ansiText}, false)
	}
	return nil
}
