package iam

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ParseTrustedProxies reads a comma-separated list of addresses and CIDR ranges.
func ParseTrustedProxies(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range strings.Split(list, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q is neither an address nor a CIDR range", s)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// behindTrustedProxies replaces the peer address of requests that came through trusted proxies with the address
// of the client. Anyone can send X-Forwarded-For, so it counts only as far as trusted proxies vouch for it:
// each proxy appends the address it was called from, hence the first untrusted one from the right is the client.
func (h *Handler) behindTrustedProxies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		client, ok := parseHop(r.RemoteAddr)
		for i := len(hops) - 1; ok && i >= 0 && h.trustsProxy(client); i-- {
			hop, valid := parseHop(hops[i])
			if !valid {
				break
			}
			client = hop
		}
		if ok {
			r.RemoteAddr = net.JoinHostPort(client.String(), "0")
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) trustsProxy(a netip.Addr) bool {
	return slices.ContainsFunc(h.Svc.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(a) })
}

// parseHop reads an address with or without a port.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	return a.Unmap().WithZone(""), err == nil
}

// clientIP is the address of the client; see behindTrustedProxies.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
