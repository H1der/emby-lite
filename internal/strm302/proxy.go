package strm302

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
)

// ProxyStream streams a remote HTTP/HTTPS media target through emby-lite
// preserving Range / 206 semantics without buffering the file in memory.
// Only invoked when a matching rule explicitly enables AllowProxyFallback.
func ProxyStream(w http.ResponseWriter, r *http.Request, targetURL string, forwardUA bool, asDownload bool, filename string) error {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, nil)
	if err != nil {
		return err
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	if ifRange := r.Header.Get("If-Range"); ifRange != "" {
		req.Header.Set("If-Range", ifRange)
	}
	if ims := r.Header.Get("If-Modified-Since"); ims != "" {
		req.Header.Set("If-Modified-Since", ims)
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	if forwardUA && strings.TrimSpace(r.UserAgent()) != "" {
		req.Header.Set("User-Agent", r.UserAgent())
	} else {
		req.Header.Set("User-Agent", defaultUserAgent)
	}
	if ip := ClientIP(r); ip != "" {
		req.Header.Set("X-Forwarded-For", ip)
	}

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	for _, hdr := range []string{
		"Content-Type",
		"Content-Length",
		"Content-Range",
		"Accept-Ranges",
		"ETag",
		"Last-Modified",
	} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if asDownload {
		name := filepath.Base(strings.TrimSpace(filename))
		if name == "" || name == "." || name == "/" {
			name = "video"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	} else if w.Header().Get("Content-Disposition") == "" {
		w.Header().Set("Content-Disposition", "inline")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)

	if r.Method == http.MethodHead {
		return nil
	}
	_, _ = io.Copy(w, resp.Body)
	return nil
}
