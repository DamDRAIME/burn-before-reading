package web

import (
	"context"
	"net"
	"net/http"
	"strings"
)

type locationKey struct{}

// ClientIP sets r.RemoteAddr to the real client IP, so that logging and the
// sender_ip stored on messages see the client rather than the proxy.
//
// With trustCloudflare, the IP comes from the CF-Connecting-IP header that
// Cloudflare sets. A missing or unparsable header leaves RemoteAddr unchanged.
// Without it, RemoteAddr (the TCP peer) is kept as is.
//
// Only enable trustCloudflare when the server cannot be reached except through
// Cloudflare (Cloudflare Tunnel, or a firewall allowing only Cloudflare's IP
// ranges): the header is plain client input, so a direct connection could set
// it to anything.
func ClientIP(trustCloudflare bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if trustCloudflare {
				if ip := net.ParseIP(r.Header.Get("CF-Connecting-IP")); ip != nil {
					r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
				}

				if loc := cloudflareLocation(r); loc != nil {
					r = r.WithContext(context.WithValue(r.Context(), locationKey{}, *loc))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// requestIP is the client IP from r.RemoteAddr (the real one once ClientIP has run).
//
// IPv4 addresses are returned in their 4-byte form: net.ParseIP always returns
// 16 bytes, which Postgres would store as the IPv6 address ::ffff:203.0.113.7,
// so queries like sender_ip = '203.0.113.7' or sender_ip << '203.0.113.0/24'
// would never match it.
func requestIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr // no port (unlikely for HTTP)
	}
	ip := net.ParseIP(host)
	if ip4 := ip.To4(); ip4 != nil {
		return ip4
	}
	return ip
}

// ClientLocation is the client's approximate location or nil when Cloudflare isn't trusted or doesn't know it.
func ClientLocation(r *http.Request) *string {
	if loc, ok := r.Context().Value(locationKey{}).(string); ok {
		return &loc
	}
	return nil
}

// cloudflareLocation returns approximate location like "Norfolk, VA" or "Lyon, FR", or nil if Cloudflare doesn't know.
func cloudflareLocation(r *http.Request) *string {
	city := strings.TrimSpace(r.Header.Get("CF-IPCity"))
	country := strings.TrimSpace(r.Header.Get("CF-IPCountry"))
	if country == "XX" || country == "T1" { // XX: unknown, T1: Tor
		country = ""
	}
	region := country
	if country == "US" || country == "CA" {
		region = r.Header.Get("CF-Region-Code") // a state or province reads better: "VA"
	}

	var loc string
	switch {
	case city != "" && region != "":
		loc = city + ", " + region
	case city != "":
		loc = city
	case country != "":
		loc = country
	default:
		return nil
	}
	return &loc
}
