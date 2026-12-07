// Unified native integration; RRC-derived extensions AGPL-3.0-only.
package main

import (
	"bytes"

	"github.com/charmbracelet/colorprofile"

	"serviceunlock/internal/extra"
	"serviceunlock/internal/render"
	"time"
)

type extraOptionsKey struct{}
type extraOptions struct{ Region, Family string }
type selection struct {
	Region           string   `json:"region"`
	RequestedFamily  string   `json:"extra_family_requested"`
	Family           int      `json:"extra_family"`
	ExpectedIDs      []string `json:"extra_expected_ids"`
	Source           string   `json:"extra_source_commit"`
	RequestedRegion  string   `json:"requested_region,omitempty"`
	DetectedCountry  string   `json:"detected_country,omitempty"`
	DetectionSource  string   `json:"detection_source,omitempty"`
	DetectionError   string   `json:"detection_error,omitempty"`
	ResolutionReason string   `json:"resolution_reason,omitempty"`
}

func makeSelection(region, mode string, family int, checks []extra.Check) *selection {
	s := &selection{Region: region, RequestedFamily: mode, Family: family, Source: extra.SourceCommit, ExpectedIDs: []string{}}
	for _, c := range checks {
		s.ExpectedIDs = append(s.ExpectedIDs, c.ID)
	}
	return s
}
func machineTerminal(r report, m measurements, elapsed time.Duration) (string, error) {
	var buf bytes.Buffer
	if err := networkLabel(&buf, r.Network); err != nil {
		return "", err
	}
	if notice := selectionNotice(r.Selection); notice != "" {
		buf.WriteString(notice + "\n")
	}
	// Explicit ANSI is confined to this machine capture; process environment is untouched.
	profile := colorprofile.NewWriter(&buf, nil)
	profile.Profile = colorprofile.TrueColor
	terminal := render.NewMachineOutput(profile)
	if err := terminal.PrintAccess(render.Report{Access: m.Access, Services: m.Services, AI: m.AI, Extra: m.Extra, Region: resolvedRegion(m.Selection), Duration: elapsed}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func resolvedRegion(s *selection) string {
	if s == nil {
		return "global"
	}
	return s.Region
}
