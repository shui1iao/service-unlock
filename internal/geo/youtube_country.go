package geo

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"serviceunlock/internal/netx"
)

// YouTubeCountryEvidence is metadata from the Premium product's own response.
// It is never a Google Search observation and never determines availability.
type YouTubeCountryEvidence struct {
	Region, Source, Problem string
}

// YouTubePremiumResponseProblem validates the final product response, separately
// from country parsing. A genuine refusal remains decisive even with no country.
func YouTubePremiumResponseProblem(resp *netx.Response) string {
	const origin = "https://www.youtube.com/premium"
	if validMetadataResponse(resp, origin, 403) == nil {
		return "untrusted YouTube Premium response (HTTP, origin, empty body or challenge)"
	}
	final, _ := url.Parse(resp.FinalURL)
	if final.Path != "/premium" && final.Path != "/premium/" {
		return "unexpected YouTube Premium destination"
	}
	if youtubeInterstitial(resp.Text()) {
		return "YouTube Premium challenge, consent or error page"
	}
	return ""
}

// Only an explicit countryCode on a recognizable /premium document is country
// evidence. Client defaults (INNERTUBE_CONTEXT_GL/contentRegion, often US) and
// links to google.cn are not Premium country assignments.
func YouTubeCountry(resp *netx.Response, origin string) YouTubeCountryEvidence {
	if origin != "https://www.youtube.com/premium" && origin != "https://www.youtube.com/premium/" {
		return YouTubeCountryEvidence{Problem: "only the Premium product response can supply its region"}
	}
	if problem := YouTubePremiumResponseProblem(resp); problem != "" {
		return YouTubeCountryEvidence{Problem: problem}
	}
	body := resp.Text()
	if !youtubeDocument(body) {
		return YouTubeCountryEvidence{Problem: "no recognizable YouTube Premium document"}
	}
	region := YouTubeRegion(body)
	if strings.Contains(body, `"countryCode"`) && region == "" {
		return YouTubeCountryEvidence{Problem: "malformed or conflicting YouTube Premium countryCode"}
	}
	if region == "" {
		return YouTubeCountryEvidence{}
	}
	return YouTubeCountryEvidence{Region: region, Source: "https://www.youtube.com/premium explicit countryCode"}
}

func youtubeInterstitial(body string) bool {
	lower := strings.ToLower(body)
	for _, marker := range []string{"g-recaptcha", "<title>before you continue", "our systems have detected unusual traffic", "unusual traffic from", "sign in to confirm you're not a bot", "sign in to confirm you’re not a bot", "<title>error", "<title>oops", "<title>500", "<title>sorry", "<title>something went wrong"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func youtubeDocument(body string) bool {
	return strings.Contains(body, "ytInitialData") || strings.Contains(body, "ytcfg.set") ||
		strings.Contains(body, `"INNERTUBE_CONTEXT"`) || strings.Contains(body, `"INNERTUBE_API_KEY"`)
}

var youtubeMusicCountry = regexp.MustCompile(`"(INNERTUBE_CONTEXT_GL|contentRegion|countryCode)"\s*:\s*"([^"]*)"`)
var youtubeMusicCountryKey = regexp.MustCompile(`"(?:INNERTUBE_CONTEXT_GL|contentRegion|countryCode)"\s*:`)

// Read only the Music product's own response. Without a direct countryCode,
// require corroboration between its client country and content region fields.
func youtubeMusicRegion(resp *netx.Response, home string, allowedStatus ...int) string {
	if validMetadataResponse(resp, home, allowedStatus...) == nil {
		return ""
	}
	final, _ := url.Parse(resp.FinalURL)
	body := resp.Text()
	if final.Path != "/" && final.Path != "" || youtubeInterstitial(body) || !youtubeDocument(body) {
		return ""
	}
	matches := youtubeMusicCountry.FindAllStringSubmatch(body, -1)
	if len(matches) != len(youtubeMusicCountryKey.FindAllStringIndex(body, -1)) {
		return ""
	}
	var region string
	var direct, client, content bool
	for _, match := range matches {
		code := metadataCountry(match[2])
		if code == "" || region != "" && code != region {
			return ""
		}
		region = code
		switch match[1] {
		case "countryCode":
			direct = true
		case "INNERTUBE_CONTEXT_GL":
			client = true
		case "contentRegion":
			content = true
		}
	}
	if direct || client && content {
		return region
	}
	return ""
}

// YouTubeMetadata is retained for source compatibility only. A normal homepage
// cannot supply the Premium product's country; no auxiliary request is made.
func YouTubeMetadata(context.Context, *netx.Stack, netx.Family) YouTubeCountryEvidence {
	return YouTubeCountryEvidence{Problem: "Premium country requires its own /premium response; homepage fallback disabled"}
}

// ApplyYouTubeCountry is a compatibility no-op. YouTube must never overwrite a
// Google Search value, region, detail or error, including when it reports CN.
func ApplyYouTubeCountry([]Result, YouTubeCountryEvidence) {}
