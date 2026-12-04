package strm302

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// NormalizeStrmURL parses and safely normalizes an HTTP/HTTPS STRM URL so that
// unescaped non-ASCII characters and spaces in path segments are encoded once
// without double-encoding already percent-encoded segments.
func NormalizeStrmURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty strm url")
	}

	// Split off query and fragment manually first so raw spaces/brackets in path
	// do not break url.Parse in Go's strict parser.
	schemeIdx := strings.Index(raw, "://")
	if schemeIdx <= 0 {
		return "", errors.New("invalid url scheme")
	}
	scheme := strings.ToLower(raw[:schemeIdx])
	if scheme != "http" && scheme != "https" {
		return "", errors.New("unsupported url scheme: " + scheme)
	}
	rest := raw[schemeIdx+3:]

	fragment := ""
	if idx := strings.IndexByte(rest, '#'); idx >= 0 {
		fragment = rest[idx+1:]
		rest = rest[:idx]
	}
	rawQuery := ""
	if idx := strings.IndexByte(rest, '?'); idx >= 0 {
		rawQuery = rest[idx+1:]
		rest = rest[:idx]
	}

	authority := rest
	rawPath := ""
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		authority = rest[:idx]
		rawPath = rest[idx:]
	}
	if strings.TrimSpace(authority) == "" {
		return "", errors.New("missing url host")
	}

	encodedPath := normalizeURLPath(rawPath)
	rebuilt := scheme + "://" + authority + encodedPath
	if rawQuery != "" {
		rebuilt += "?" + rawQuery
	}
	if fragment != "" {
		rebuilt += "#" + fragment
	}
	parsed, err := url.Parse(rebuilt)
	if err != nil || parsed.Host == "" {
		return "", errors.New("invalid strm url")
	}
	return parsed.String(), nil
}

func normalizeURLPath(rawPath string) string {
	if rawPath == "" {
		return ""
	}
	segs := strings.Split(rawPath, "/")
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		if decoded, err := url.PathUnescape(seg); err == nil {
			segs[i] = url.PathEscape(decoded)
		} else {
			segs[i] = url.PathEscape(seg)
		}
	}
	return strings.Join(segs, "/")
}

// IsPrivateOrLoopbackHost reports whether a URL host (with or without port)
// points to loopback, RFC1918/ULA/CGNAT/link-local private IP, localhost,
// .local/.internal, or a single-label container/LAN hostname (e.g. "openlist").
func IsPrivateOrLoopbackHost(hostPort string) bool {
	host := strings.TrimSpace(hostPort)
	if host == "" {
		return true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") ||
		strings.HasSuffix(lower, ".lan") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return true
		}
		// Carrier-grade NAT 100.64.0.0/10 (Tailscale / private overlays).
		if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		return false
	}
	// Single-label hostnames like "openlist", "alist", "cd2" are internal/Docker DNS names.
	return !strings.Contains(lower, ".")
}

// SameHostFold checks whether two URLs share the same host:port (case-insensitive).
func SameHostFold(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	return strings.EqualFold(ua.Host, ub.Host)
}

// ExtractURLExpiry inspects common cloud-drive signed link query parameters
// (e.g. 115 `t=`, OSS `Expires=`/`x-oss-expires=`, auth_key `<ts>-...`)
// and returns the earliest valid future expiration time if found.
func ExtractURLExpiry(rawURL string, now time.Time) (time.Time, bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return time.Time{}, false
	}
	q := u.Query()
	if len(q) == 0 {
		return time.Time{}, false
	}

	var earliest time.Time
	found := false
	considerUnix := func(ts int64) {
		// Handle millisecond timestamps.
		if ts > 1_000_000_000_000 {
			ts /= 1000
		}
		// Must be a plausible future Unix timestamp (between now and now+30d).
		if ts <= now.Unix() || ts > now.Add(30*24*time.Hour).Unix() {
			return
		}
		exp := time.Unix(ts, 0)
		if !found || exp.Before(earliest) {
			earliest = exp
			found = true
		}
	}

	for key, vals := range q {
		if len(vals) == 0 {
			continue
		}
		val := strings.TrimSpace(vals[0])
		if val == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "t", "e", "exp", "expires", "expire", "x-oss-expires", "x-cos-expires", "x-amz-expires":
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				// Relative seconds (like X-Amz-Expires=3600) vs absolute unix timestamp.
				if n > 0 && n <= 7*24*3600 && strings.HasPrefix(strings.ToLower(key), "x-") {
					considerUnix(now.Unix() + n)
				} else {
					considerUnix(n)
				}
			}
		case "auth_key":
			// Common Aliyun/CDN format: <unix_ts>-<rand>-<uid>-<hash>
			if parts := strings.SplitN(val, "-", 2); len(parts) >= 1 {
				if n, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
					considerUnix(n)
				}
			}
		}
	}
	return earliest, found
}

// ClientIP extracts the best-effort client IP from an incoming HTTP request.
func ClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if first != "" {
			return first
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
