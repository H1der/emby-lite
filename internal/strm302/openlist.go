package strm302

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type openListFsGetReq struct {
	Path     string `json:"path"`
	Password string `json:"password,omitempty"`
}

type openListFsGetResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Name     string `json:"name"`
		Size     int64  `json:"size"`
		IsDir    bool   `json:"is_dir"`
		RawURL   string `json:"raw_url"`
		Provider string `json:"provider"`
	} `json:"data"`
}

func resolveOpenListAPI(ctx context.Context, cr *compiledRule, inputURL, userAgent, clientIP string) (*Resolution, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cr.rule.OpenListBaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("openlist_base_url is empty")
	}

	fsPath, err := extractOpenListPath(inputURL, cr.rule)
	if err != nil {
		return nil, err
	}

	timeout := time.Duration(cr.rule.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultTimeoutSeconds * time.Second
	}
	client := &http.Client{Timeout: timeout}

	ua := defaultUserAgent
	if cr.rule.ForwardUserAgent && strings.TrimSpace(userAgent) != "" {
		ua = strings.TrimSpace(userAgent)
	}

	apiURL := baseURL + "/api/fs/get"
	payload, _ := json.Marshal(openListFsGetReq{
		Path:     fsPath,
		Password: cr.openListPassword,
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", ua)
	if cr.openListToken != "" {
		req.Header.Set("Authorization", cr.openListToken)
	}
	if clientIP != "" {
		req.Header.Set("X-Forwarded-For", clientIP)
	}

	res := &Resolution{
		RuleID:       cr.rule.ID,
		RuleName:     cr.rule.Name,
		RewrittenURL: inputURL,
		ForwardUA:    cr.rule.ForwardUserAgent,
	}

	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		res.Hops = append(res.Hops, HopTrace{
			Hop:        1,
			Method:     http.MethodPost,
			RequestURL: apiURL,
			DurationMs: elapsed,
			Note:       "path=" + fsPath + " err=" + err.Error(),
		})
		return res, fmt.Errorf("openlist /api/fs/get failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	trace := HopTrace{
		Hop:        1,
		Method:     http.MethodPost,
		RequestURL: apiURL,
		StatusCode: resp.StatusCode,
		DurationMs: elapsed,
		Note:       "path=" + fsPath,
	}
	if resp.StatusCode != http.StatusOK {
		res.Hops = append(res.Hops, trace)
		return res, fmt.Errorf("openlist /api/fs/get returned HTTP %d", resp.StatusCode)
	}

	var parsed openListFsGetResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		res.Hops = append(res.Hops, trace)
		return res, fmt.Errorf("decode openlist response: %w", err)
	}
	if parsed.Code != 200 {
		trace.Note = fmt.Sprintf("path=%s code=%d msg=%s", fsPath, parsed.Code, parsed.Message)
		res.Hops = append(res.Hops, trace)
		return res, fmt.Errorf("openlist error (%d): %s", parsed.Code, parsed.Message)
	}

	rawURL := strings.TrimSpace(parsed.Data.RawURL)
	if rawURL == "" {
		trace.Note = "openlist 返回空 raw_url"
		res.Hops = append(res.Hops, trace)
		return res, fmt.Errorf("openlist returned empty raw_url for %q", fsPath)
	}
	if strings.HasPrefix(rawURL, "/") {
		rawURL = baseURL + rawURL
	}
	trace.Location = rawURL

	// Detect OpenList proxy endpoint (/p/...) on the same OpenList host.
	uRaw, parseErr := url.Parse(rawURL)
	if parseErr == nil && SameHostFold(baseURL, rawURL) && strings.HasPrefix(uRaw.Path, "/p/") {
		if cr.rule.AllowProxyFallback {
			trace.Note = "OpenList 返回代理地址 /p/，触发服务端反代兜底"
			res.Hops = append(res.Hops, trace)
			res.Action = ActionProxy
			res.TargetURL = rawURL
			return res, nil
		}
		trace.Note = "OpenList 返回代理地址 /p/ 且未开启反代兜底"
		res.Hops = append(res.Hops, trace)
		return res, fmt.Errorf("openlist returned proxy url (/p/...) while allow_proxy_fallback is disabled")
	}

	trace.Note = fmt.Sprintf("OpenList API 解析成功 (path=%s)", fsPath)
	res.Hops = append(res.Hops, trace)
	res.Action = ActionRedirect
	res.TargetURL = rawURL
	return res, nil
}

// extractOpenListPath derives the OpenList logical path (UTF-8, leading "/")
// from a STRM URL such as "http://127.0.0.1:5244/d/115/Movies/Dune.mkv?sign=xxx".
func extractOpenListPath(rawURL string, rule Rule) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid url for openlist path extraction: %w", err)
	}
	p := u.Path
	if unescaped, err := url.PathUnescape(p); err == nil {
		p = unescaped
	}
	// Strip standard OpenList/AList download/proxy prefixes if present.
	for _, prefix := range []string{"/d/", "/p/"} {
		if strings.HasPrefix(p, prefix) {
			p = "/" + strings.TrimPrefix(p, prefix)
			break
		}
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if rule.OpenListPathPrefix != "" {
		pref := "/" + strings.Trim(rule.OpenListPathPrefix, "/")
		if pref != "/" && !strings.HasPrefix(p, pref+"/") && p != pref {
			p = pref + p
		}
	}
	if p == "" || p == "/" {
		return "", fmt.Errorf("unable to extract file path from %q", rawURL)
	}
	return p, nil
}
