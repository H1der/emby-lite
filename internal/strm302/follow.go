package strm302

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultUserAgent = "Emby-Lite/1.0"

// HopTrace records a single upstream HTTP call performed while resolving a STRM URL.
type HopTrace struct {
	Hop        int    `json:"hop"`
	Method     string `json:"method"`
	RequestURL string `json:"request_url"`
	StatusCode int    `json:"status_code"`
	Location   string `json:"location,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Note       string `json:"note,omitempty"`
}

func resolveHTTPFollow(ctx context.Context, cr *compiledRule, startURL, userAgent, clientIP string) (*Resolution, error) {
	maxHops := cr.rule.MaxHops
	if maxHops <= 0 {
		maxHops = defaultMaxHops
	}
	timeout := time.Duration(cr.rule.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultTimeoutSeconds * time.Second
	}

	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	ua := defaultUserAgent
	if cr.rule.ForwardUserAgent && strings.TrimSpace(userAgent) != "" {
		ua = strings.TrimSpace(userAgent)
	}

	res := &Resolution{
		RuleID:       cr.rule.ID,
		RuleName:     cr.rule.Name,
		RewrittenURL: startURL,
		ForwardUA:    cr.rule.ForwardUserAgent,
	}

	currentURL := startURL
	for hop := 1; hop <= maxHops; hop++ {
		hopStart := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, currentURL, nil)
		if err != nil {
			return res, fmt.Errorf("build upstream request (hop %d): %w", hop, err)
		}
		req.Header.Set("Range", "bytes=0-0")
		req.Header.Set("User-Agent", ua)
		if clientIP != "" {
			req.Header.Set("X-Forwarded-For", clientIP)
		}

		resp, err := client.Do(req)
		elapsed := time.Since(hopStart).Milliseconds()
		if err != nil {
			res.Hops = append(res.Hops, HopTrace{
				Hop:        hop,
				Method:     http.MethodGet,
				RequestURL: currentURL,
				DurationMs: elapsed,
				Note:       err.Error(),
			})
			return res, fmt.Errorf("upstream request failed (hop %d): %w", hop, err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		locRaw := strings.TrimSpace(resp.Header.Get("Location"))
		trace := HopTrace{
			Hop:        hop,
			Method:     http.MethodGet,
			RequestURL: currentURL,
			StatusCode: resp.StatusCode,
			Location:   locRaw,
			DurationMs: elapsed,
		}

		if isRedirectStatus(resp.StatusCode) && locRaw != "" {
			nextURL, err := resolveRedirectLocation(currentURL, locRaw)
			if err != nil {
				trace.Note = "invalid Location header"
				res.Hops = append(res.Hops, trace)
				return res, fmt.Errorf("invalid redirect location %q: %w", locRaw, err)
			}
			trace.Location = nextURL

			parsedNext, _ := url.Parse(nextURL)
			isExternalPublic := parsedNext != nil && !SameHostFold(currentURL, nextURL) && !IsPrivateOrLoopbackHost(parsedNext.Host)
			if isExternalPublic {
				trace.Note = "已抵达公网直链，停止跟随并返回 302"
				res.Hops = append(res.Hops, trace)
				res.Action = ActionRedirect
				res.TargetURL = nextURL
				return res, nil
			}
			if hop == maxHops {
				trace.Note = "达到最大跟随跳数，返回当前 Location"
				res.Hops = append(res.Hops, trace)
				res.Action = ActionRedirect
				res.TargetURL = nextURL
				return res, nil
			}
			trace.Note = "继续跟随中间跳转"
			res.Hops = append(res.Hops, trace)
			currentURL = nextURL
			continue
		}

		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
			if cr.rule.AllowProxyFallback {
				trace.Note = "上游直接返回媒体流，触发反代兜底"
				res.Hops = append(res.Hops, trace)
				res.Action = ActionProxy
				res.TargetURL = currentURL
				return res, nil
			}
			trace.Note = "上游直接返回 200/206 且未开启反代兜底"
			res.Hops = append(res.Hops, trace)
			return res, fmt.Errorf("upstream returned HTTP %d without 302 redirect (enable allow_proxy_fallback to proxy)", resp.StatusCode)
		}

		trace.Note = fmt.Sprintf("上游返回异常状态码 %d", resp.StatusCode)
		res.Hops = append(res.Hops, trace)
		return res, fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}

	return res, fmt.Errorf("exceeded max redirect hops (%d)", maxHops)
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func resolveRedirectLocation(baseURL, loc string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(loc)
	if err != nil {
		// Retry after normalizing raw non-ASCII locations returned by some NAS servers.
		norm, nErr := NormalizeStrmURL(loc)
		if nErr != nil {
			return "", err
		}
		return norm, nil
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return "", fmt.Errorf("unsupported redirect scheme %q", resolved.Scheme)
	}
	return resolved.String(), nil
}
