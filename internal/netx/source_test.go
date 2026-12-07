package netx

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func localSource(t *testing.T, family int) net.IP {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range addresses {
			ip, _, err := net.ParseCIDR(addr.String())
			if err != nil || !ip.IsGlobalUnicast() || (ip.To4() != nil) != (family == 4) {
				continue
			}
			if ValidateSourceIP(ip) == nil {
				return ip
			}
		}
	}
	t.Skipf("no assigned IPv%d source on this test host", family)
	return nil
}

func TestSourceBoundRealSocketsAndRedirects(t *testing.T) {
	for _, family := range []int{4, 6} {
		t.Run(fmt.Sprint(family), func(t *testing.T) {
			ip := localSource(t, family)
			listener, err := net.Listen(fmt.Sprintf("tcp%d", family), net.JoinHostPort(ip.String(), "0"))
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var seen []string
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				host, _, err := net.SplitHostPort(r.RemoteAddr)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				seen = append(seen, host)
				mu.Unlock()
				if r.URL.Path == "/start" {
					http.Redirect(w, r, "/final", http.StatusFound)
					return
				}
				fmt.Fprint(w, "bound response")
			}))
			server.Listener.Close()
			server.Listener = listener
			server.Start()
			defer server.Close()
			t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
			t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
			owned := append(net.IP(nil), ip...)
			stack, err := New(context.Background(), Options{Timeout: time.Second, SourceIP: owned})
			if err != nil {
				t.Fatal(err)
			}
			defer stack.Close()
			for i := range owned {
				owned[i] = 0
			} // The transport must own its source bytes.
			got, err := stack.Do(context.Background(), 0, Request{URL: server.URL + "/start"})
			if err != nil || got.Text() != "bound response" {
				t.Fatal(got, err)
			}
			wrong := V6
			if family == 6 {
				wrong = V4
			}
			if _, err = stack.Do(context.Background(), wrong, Request{URL: server.URL}); err == nil {
				t.Fatal("wrong-family Do fell back")
			}
			if _, err = stack.HTTP(wrong).Get(server.URL); err == nil {
				t.Fatal("wrong-family HTTP fell back")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 2 {
				t.Fatal("unexpected/fallback requests", seen)
			}
			for _, source := range seen {
				if !net.ParseIP(source).Equal(ip) {
					t.Fatal("source changed", source, ip)
				}
			}
			t.Logf("IPv%d initial+redirect peer IP = %s; opposite family rejected without request", family, ip)
		})
	}
}

func TestRejectUnassignedAndInvalidSourceWithoutFallback(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "0.0.0.0", "::", "224.0.0.1", "fe80::1", "192.0.2.200"} {
		if _, err := New(context.Background(), Options{SourceIP: net.ParseIP(s)}); err == nil {
			t.Fatalf("accepted invalid/unassigned source %s", s)
		}
	}
	if _, err := DefaultSourceIP(5); err == nil {
		t.Fatal("invalid family accepted")
	}
}
