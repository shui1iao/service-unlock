package extra

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestSourceBoundTLSCookiesRedirectsAndHTTP1Clone(t *testing.T) {
	for _, family := range []int{4, 6} {
		t.Run(fmt.Sprint(family), func(t *testing.T) {
			var ip net.IP
			interfaces, err := net.Interfaces()
			if err != nil {
				t.Fatal(err)
			}
			for _, iface := range interfaces {
				if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
					continue
				}
				addrs, err := iface.Addrs()
				if err != nil {
					t.Fatal(err)
				}
				for _, addr := range addrs {
					candidate, _, err := net.ParseCIDR(addr.String())
					if err == nil && candidate.IsGlobalUnicast() && (candidate.To4() != nil) == (family == 4) {
						ip = candidate
						break
					}
				}
				if ip != nil {
					break
				}
			}
			if ip == nil {
				t.Skipf("no assigned IPv%d source", family)
			}
			listener, err := net.Listen(fmt.Sprintf("tcp%d", family), net.JoinHostPort(ip.String(), "0"))
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var seen []string
			cookieSeen := false
			http1Seen := false
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				host, _, err := net.SplitHostPort(r.RemoteAddr)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				seen = append(seen, host)
				if r.URL.Path == "/final" {
					c, err := r.Cookie("bound")
					cookieSeen = err == nil && c.Value == "yes"
				}
				if r.URL.Path == "/h1" {
					http1Seen = r.ProtoMajor == 1
				}
				mu.Unlock()
				if r.URL.Path == "/start" {
					http.SetCookie(w, &http.Cookie{Name: "bound", Value: "yes", Path: "/"})
					http.Redirect(w, r, "/final", 302)
					return
				}
				fmt.Fprint(w, "source bound")
			}))
			server.Listener.Close()
			server.Listener = listener
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()
			pool := x509.NewCertPool()
			pool.AddCert(server.Certificate())
			owned := append(net.IP(nil), ip...)
			client, err := NewClientWithSource(family, time.Second, owned)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			tr := client.HTTP.Transport.(*http.Transport)
			tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com", MinVersion: tls.VersionTLS12}
			for i := range owned {
				owned[i] = 0
			}
			t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
			cookies := client.withCookies()
			got, err := cookies.do(context.Background(), request{URL: server.URL + "/start"})
			if err != nil || got.Text != "source bound" {
				t.Fatal(got, err)
			}
			h1, err := cookies.huluHTTP1Client()
			if err != nil {
				t.Fatal(err)
			}
			defer h1.CloseIdleConnections()
			response, err := h1.Get(server.URL + "/h1")
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 3 || !cookieSeen || !http1Seen {
				t.Fatal(seen, cookieSeen, http1Seen)
			}
			for _, source := range seen {
				if !net.ParseIP(source).Equal(ip) {
					t.Fatal("source changed", source, ip)
				}
			}
			t.Logf("IPv%d TLS+cookie redirect+HTTP1 clone peer IP = %s", family, ip)
		})
	}
}

func TestSourceClientRejectsMismatchAndUnassigned(t *testing.T) {
	for _, tc := range []struct {
		family int
		ip     string
	}{{4, "2001:db8::1"}, {6, "192.0.2.200"}, {4, "192.0.2.200"}, {4, "127.0.0.1"}, {0, "192.0.2.200"}} {
		if _, err := NewClientWithSource(tc.family, time.Second, net.ParseIP(tc.ip)); err == nil {
			t.Fatal("invalid source accepted", tc)
		}
	}
}
