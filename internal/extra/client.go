// SPDX-License-Identifier: AGPL-3.0-only
package extra

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"serviceunlock/internal/netx"
)

const maxBody = 4 << 20
const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36"

type request struct {
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	BodyBase64 string            `json:"body_base64"`
}
type response struct {
	Status        int
	Text, Final   string
	Header        http.Header
	HTTP1Fallback bool
}
type Client struct {
	HTTP    *http.Client
	Family  int
	Timeout time.Duration
}

// NewClient preserves the original family-only API for existing callers/tests.
// Full-run source pinning should use NewClientWithSource instead.
func NewClient(family int, timeout time.Duration) *Client {
	return newClient(family, timeout, nil)
}

// NewClientWithSource pins all service requests, redirects, cookie flows,
// automatic-country lookup and HTTP/1.1 fallback to the same local source.
// An invalid source or incompatible family fails construction, never falls back
// to a system-selected address. ip must be local, not an external NAT address.
func NewClientWithSource(family int, timeout time.Duration, ip net.IP) (*Client, error) {
	if family != 4 && family != 6 {
		return nil, fmt.Errorf("source family must be 4 or 6")
	}
	if err := netx.ValidateSourceIP(ip); err != nil {
		return nil, err
	}
	if (ip.To4() != nil) != (family == 4) {
		return nil, fmt.Errorf("IPv%d checks are untested: incompatible source IP %s", family, ip)
	}
	return newClient(family, timeout, ip), nil
}

func newClient(family int, timeout time.Duration, ip net.IP) *Client {
	dialer := &net.Dialer{Timeout: timeout}
	if ip != nil {
		// Own the address bytes so caller mutation cannot change the source.
		ip = append(net.IP(nil), ip...)
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		dialer.LocalAddr = &net.TCPAddr{IP: ip}
	}
	tr := &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, DisableCompression: true, MaxIdleConns: 32, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: timeout,
		DialContext: func(ctx context.Context, _ string, address string) (net.Conn, error) {
			// Keep system DNS resolution independent of business-source binding;
			// a v6 service may still need a locally routed IPv4 DNS resolver.
			return dialer.DialContext(ctx, "tcp"+strconv.Itoa(family), address)
		}}
	return &Client{HTTP: &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("redirect limit")
		}
		if r.URL.Scheme != "https" || r.URL.User != nil {
			return fmt.Errorf("unsafe redirect")
		}
		return nil
	}}, Family: family, Timeout: timeout}
}
func (c *Client) Close() { c.HTTP.CloseIdleConnections() }
func (c *Client) withCookies() *Client {
	copy := *c
	h := *c.HTTP
	h.Jar, _ = cookiejar.New(nil)
	copy.HTTP = &h
	return &copy
}
func bounded(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBody {
		return nil, fmt.Errorf("response exceeds 4 MiB")
	}
	return data, nil
}
func (c *Client) do(ctx context.Context, q request) (response, error) {
	return c.doWithHuluFallback(ctx, q, false)
}
func (c *Client) doWithHuluFallback(ctx context.Context, q request, allow bool) (result response, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	u, err := url.Parse(q.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return response{}, fmt.Errorf("unsafe or invalid source URL")
	}
	body := []byte(q.Body)
	if q.BodyBase64 != "" {
		body, err = base64.StdEncoding.DecodeString(q.BodyBase64)
		if err != nil {
			return response{}, err
		}
	}
	method := q.Method
	if method == "" {
		method = "GET"
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return response{}, err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept-Encoding", "gzip")
	for k, v := range q.Headers {
		if strings.EqualFold(k, "host") {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	raw, err := c.HTTP.Do(req)
	usedHTTP1 := false
	defer func() {
		if usedHTTP1 && err != nil {
			err = fmt.Errorf("Hulu HTTP/1.1 fallback after typed HTTP/2 stream error: %w", err)
		}
	}()
	if allow && method == http.MethodGet && q.Body == "" && q.BodyBase64 == "" && u.String() == "https://id.hulu.jp/" && err != nil && ctx.Err() == nil && isHuluProtocolError(err) {
		if raw != nil && raw.Body != nil {
			raw.Body.Close()
		}
		h1, cloneErr := c.huluHTTP1Client()
		if cloneErr != nil {
			return response{}, fmt.Errorf("Hulu HTTP/2 failure; cannot apply HTTP/1.1 fallback: %w", err)
		}
		defer h1.CloseIdleConnections()
		usedHTTP1 = true
		raw, err = h1.Do(req.Clone(ctx))
		if err != nil {
			return response{}, err
		}
	}
	if err != nil {
		return response{}, err
	}
	defer raw.Body.Close()
	data := []byte{}
	if method != "HEAD" {
		data, err = bounded(raw.Body)
		if err != nil {
			return response{}, err
		}
		switch strings.ToLower(strings.TrimSpace(raw.Header.Get("Content-Encoding"))) {
		case "", "identity":
		case "gzip":
			gz, e := gzip.NewReader(bytes.NewReader(data))
			if e != nil {
				return response{}, e
			}
			data, err = bounded(gz)
			gz.Close()
			if err != nil {
				return response{}, err
			}
		default:
			return response{}, fmt.Errorf("unsupported content encoding")
		}
	}
	if ctx.Err() != nil {
		return response{}, ctx.Err()
	}
	r := response{Status: raw.StatusCode, Text: string(data), Final: raw.Request.URL.String(), Header: raw.Header, HTTP1Fallback: usedHTTP1}
	if r.Status == 429 || r.Status >= 500 || r.Status < 200 {
		return r, fmt.Errorf("unexpected HTTP %d", r.Status)
	}
	if method != "HEAD" && r.Status >= 200 && r.Status < 300 && strings.TrimSpace(r.Text) == "" {
		return r, fmt.Errorf("empty response body")
	}
	if r.Status >= 200 {
		for _, m := range []string{"cf_chl_opt", "_cf_chl", "just a moment", "cf-browser-verification", "enable javascript and cookies to continue"} {
			if strings.Contains(strings.ToLower(r.Text), m) {
				return r, fmt.Errorf("challenged before reaching service")
			}
		}
	}
	return r, nil
}
func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func rx(text, pattern string) string {
	m := regexp.MustCompile(pattern).FindStringSubmatch(text)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}
func has(text, pattern string) bool { return regexp.MustCompile(pattern).MatchString(text) }
func field(text, key string) string {
	return rx(text, `"`+regexp.QuoteMeta(key)+`"\s*:\s*(?:"([^"]*)"|(?:true|false|-?[0-9]+))`)
}
func scalar(text, key string) string {
	m := regexp.MustCompile(`"` + regexp.QuoteMeta(key) + `"\s*:\s*("([^"]*)"|true|false|-?[0-9]+)`).FindStringSubmatch(text)
	if len(m) < 3 {
		return ""
	}
	if strings.HasPrefix(m[1], `"`) {
		return m[2]
	}
	return m[1]
}
func pathSegment(final string, index int) string {
	u, err := url.Parse(final)
	if err != nil {
		return ""
	}
	parts := strings.Split(u.Path, "/")
	if index < len(parts) {
		return strings.ToUpper(parts[index])
	}
	return ""
}
func hmacSignature(text, key string) string {
	h := hmac.New(sha1.New, []byte(key))
	h.Write([]byte(text))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}
func validJSON(text string) bool { return json.Valid([]byte(text)) }

// jsonRegion is for metadata only: reject duplicate, list-contained, non-string
// or invalid country fields rather than picking a possible market.
func jsonRegion(r response, key string) string {
	if !regionResponse(r) || !validJSON(r.Text) {
		return ""
	}
	dec := json.NewDecoder(strings.NewReader(r.Text))
	dec.UseNumber()
	var region string
	seen := false
	var visit func(inList bool) bool
	visit = func(inList bool) bool {
		tok, _ := dec.Token() // The input has already passed json.Valid.
		switch tok {
		case json.Delim('{'):
			for dec.More() {
				k, _ := dec.Token()
				if k == key {
					var value string
					if seen || inList || dec.Decode(&value) != nil {
						return false
					}
					seen, region = true, country(value)
				} else if !visit(inList) {
					return false
				}
			}
		case json.Delim('['):
			for dec.More() {
				if !visit(true) {
					return false
				}
			}
		default:
			return true
		}
		_, _ = dec.Token()
		return true
	}
	if !visit(false) {
		return ""
	}
	return region
}

// embeddedRegion is for existing inline configuration fields, not free-text
// country names. Count all occurrences of the key, including non-string ones.
func embeddedRegion(body, key string) string {
	matches := regexp.MustCompile(`(?:^|[^\\])"`+regexp.QuoteMeta(key)+`"\s*:\s*`).FindAllStringIndex(body, 2)
	if len(matches) != 1 {
		return ""
	}
	return country(rx(body[matches[0][1]:], `^"([A-Za-z]{2})"\s*(?:[,};<]|$)`))
}

func regionResponse(r response) bool {
	return !strings.EqualFold(strings.TrimSpace(r.Header.Get("Cf-Mitigated")), "challenge") &&
		!has(r.Text, `(?i)^\s*403 ERROR\b|<title>\s*(?:403 ERROR|Access Denied|Request Blocked)\s*</title>`)
}

func responseRegionCookie(r response, key string) string {
	if r.Status != 200 || !regionResponse(r) {
		return ""
	}
	var values []string
	for _, line := range r.Header.Values("Set-Cookie") {
		pair, _, _ := strings.Cut(line, ";")
		name, value, ok := strings.Cut(pair, "=")
		if ok && strings.TrimSpace(name) == key {
			values = append(values, value)
		}
	}
	if len(values) != 1 {
		return ""
	}
	return country(values[0])
}
