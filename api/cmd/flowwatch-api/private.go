package main

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/StealthCat/FlowWatch/api/read"
)

var errNetwork = errors.New("expected loopback or a private listener with an exact HTTPS origin and trusted proxy")

func network(listen, origin, proxy string) (netip.AddrPort, string, netip.Addr, error) {
	a, err := netip.ParseAddrPort(listen)
	ip := a.Addr()
	if err != nil || a.Port() == 0 || ip.Zone() != "" || ip.Is4In6() || !(ip.IsPrivate() || ip.IsLoopback()) {
		return a, "", netip.Addr{}, errNetwork
	}
	if ip.IsLoopback() && proxy == "" && origin == "" {
		return a, "https://" + a.String(), netip.Addr{}, nil
	}
	trusted, err := netip.ParseAddr(proxy)
	if err != nil || trusted.Zone() != "" || trusted.Is4In6() ||
		!(trusted.IsPrivate() || ip.IsLoopback() && trusted.IsLoopback()) || !validOrigin(origin) {
		return a, "", netip.Addr{}, errNetwork
	}
	return a, origin, trusted, nil
}

func validOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Hostname() == "" || origin != "https://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != p {
			return false
		}
	}
	h := u.Hostname()
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.Zone() == "" && !ip.Is4In6() && (ip.IsPrivate() || ip.IsLoopback())
	}
	if len(h) > 253 || strings.ContainsAny(u.Host, "[]") {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}

// Only a direct peer at the configured address can supply client metadata.
// Require the proxy to overwrite the header, never append an untrusted chain.
func proxyOnly(next http.Handler, origin string, proxy netip.Addr) http.Handler {
	if !proxy.IsValid() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		client, e := netip.ParseAddr(r.Header.Get("X-Forwarded-For"))
		origins := r.Header.Values("Origin")
		client = client.Unmap()
		if err != nil || peer.Addr().Unmap() != proxy || r.TLS == nil || "https://"+r.Host != origin ||
			len(r.Header.Values("X-Forwarded-For")) != 1 || e != nil || client.Zone() != "" || client.IsUnspecified() || client.IsMulticast() ||
			len(origins) > 1 || len(origins) == 1 && origins[0] != origin {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":"forbidden"}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var errDetail = errors.New("invalid detail configuration")

func detail(endpoint, ca string, retention time.Duration) (*read.ClickHouse, error) {
	if os.Getenv("FLOWWATCH_FLOW_OUTPUT") != "on" || os.Getenv("FLOWWATCH_DETAIL_STORAGE") != "on" {
		return nil, nil
	}
	pass, inline := os.LookupEnv("FLOWWATCH_READ_PASSWORD")
	path, mounted := os.LookupEnv("FLOWWATCH_READ_PASSWORD_FILE")
	if inline == mounted {
		return nil, errDetail
	}
	if mounted {
		f, err := os.Open(path)
		if err != nil {
			return nil, errDetail
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return nil, errDetail
		}
		b, err := io.ReadAll(io.LimitReader(f, 4097))
		if err != nil || len(b) > 4096 {
			return nil, errDetail
		}
		pass = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	}
	if strings.TrimSpace(pass) == "" || strings.ContainsAny(pass, "\r\n\x00") {
		return nil, errDetail
	}
	var pem []byte
	if ca != "" {
		var err error
		pem, err = os.ReadFile(ca)
		if err != nil || len(pem) == 0 {
			return nil, errDetail
		}
	}
	return read.NewClickHouseWithCA(endpoint, os.Getenv("FLOWWATCH_READ_USER"), pass, retention, pem)
}
