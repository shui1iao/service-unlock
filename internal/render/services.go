// Terminal-only interpretation of consumer-service observations.
// MIT License; Copyright (c) 2026 Remnawave.
package render

import "serviceunlock/internal/geo"

func (o *Output) serviceRows(results []geo.Result) []displayRow {
	rows := make([]displayRow, 0, len(results))
	for _, r := range results {
		label, region, style := "○ Unknown", "", o.Theme.Error
		if r.Check.Kind == geo.KindCountry {
			region = regionCode(r.Value)
		} else {
			region = regionCode(r.Region)
		}
		if r.Err == nil {
			switch r.Check.Kind {
			case geo.KindCountry:
				if region != "" {
					label, style = "● Yes", o.Theme.Good
				}
			case geo.KindAvailability:
				if r.Value == "yes" {
					label, style = "● Yes", o.Theme.Good
				} else if r.Value == "no" {
					label, style = "● No", o.Theme.Bad
				}
			case geo.KindBlocked:
				if r.Value == "yes" {
					label, style = "● No", o.Theme.Bad
					if r.Check.ID == "google_captcha" && region == "CN" {
						label = "● No (HK redirect)"
					}
				} else if r.Value == "no" {
					label, style = "● Yes", o.Theme.Good
				}
			}
		}
		rows = append(rows, displayRow{service: terminalName("geo", r.Check.ID, r.Check.Name), result: label, region: region, style: style})
	}
	return rows
}
