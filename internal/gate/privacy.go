package gate

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/jenh/7minuteinference/internal/config"
)

// ParseTrustedProxies compiles IP/CIDR entries into netip.Prefixes for fast checks.
func ParseTrustedProxies(entries []string) []netip.Prefix {
	var out []netip.Prefix
	for _, raw := range entries {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if p, err := netip.ParsePrefix(raw); err == nil {
			out = append(out, p.Masked())
			continue
		}
		if addr, err := netip.ParseAddr(raw); err == nil {
			addr = addr.Unmap()
			bits := 128
			if addr.Is4() {
				bits = 32
			}
			out = append(out, netip.PrefixFrom(addr, bits))
		}
	}
	return out
}

// ResolveClientIP returns the real client IP string. X-Forwarded-For is honored
// ONLY when r.RemoteAddr belongs to trustedProxies, selecting the rightmost
// non-trusted hop to prevent client-supplied header spoofing.
func ResolveClientIP(r *http.Request, trustedProxies []netip.Prefix) string {
	remote := parseAddr(r.RemoteAddr)
	if !remote.IsValid() || !isTrusted(remote, trustedProxies) {
		return r.RemoteAddr
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return remote.String()
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := parseAddr(strings.TrimSpace(parts[i]))
		if !candidate.IsValid() {
			continue
		}
		if !isTrusted(candidate, trustedProxies) {
			return candidate.String()
		}
	}
	return remote.String()
}

func isTrusted(addr netip.Addr, prefixes []netip.Prefix) bool {
	addr = addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func parseAddr(raw string) netip.Addr {
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		host = raw
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}

// FormatClientIP formats a remote address according to the configured privacy mode.
func FormatClientIP(remoteAddr, mode, salt string) string {
	addr := parseAddr(remoteAddr)
	if !addr.IsValid() {
		return "unknown"
	}

	switch mode {
	case config.IPModeFull:
		return addr.String()
	case config.IPModeHashed:
		h := sha256.New()
		h.Write([]byte(salt))
		h.Write([]byte{0})
		h.Write([]byte(addr.String()))
		return "ip:" + hex.EncodeToString(h.Sum(nil))[:12]
	default: // masked
		if addr.Is4() {
			p, _ := addr.Prefix(24)
			return p.Masked().Addr().String()
		}
		p, _ := addr.Prefix(48)
		return p.Masked().Addr().String()
	}
}
