package server_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestDanmakuConfigOptionalEnabled(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// Explicit enabled=true with valid config.
	rec := doJSON(t, h, http.MethodPut, "/api/admin/danmaku/config", token, map[string]any{
		"enabled":      true,
		"api_url":      "https://api.dandanplay.net",
		"app_id":       "app-id",
		"ch_convert":   1,
		"max_comments": 8000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("enable danmaku config: %d %s", rec.Code, rec.Body.String())
	}
	if got := decodeObject(t, rec.Body.Bytes()); got["enabled"] != true {
		t.Fatalf("expected enabled=true after explicit enable, got %v", got)
	}

	// Save without `enabled`: the live enabled value must be preserved.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/danmaku/config", token, map[string]any{
		"api_url":      "https://api.dandanplay.net/v2",
		"app_id":       "app-id-2",
		"ch_convert":   1,
		"max_comments": 5000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save danmaku config without enabled: %d %s", rec.Code, rec.Body.String())
	}
	got := decodeObject(t, rec.Body.Bytes())
	if got["enabled"] != true {
		t.Fatalf("omitting enabled must preserve true, got %v", got)
	}
	if got["app_id"] != "app-id-2" {
		t.Fatalf("sibling fields must be applied, got %v", got)
	}

	// Explicit null is rejected instead of being coerced to false.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/danmaku/config", token, map[string]any{
		"enabled": nil,
		"api_url": "https://api.dandanplay.net",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("explicit null enabled should 400, got %d %s", rec.Code, rec.Body.String())
	}
	if cfg := decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/danmaku/config", token, nil).Body.Bytes()); cfg["enabled"] != true {
		t.Fatalf("rejected null must not mutate enabled, got %v", cfg)
	}

	// Explicit enabled=false flips the shared switch.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/danmaku/config", token, map[string]any{
		"enabled": false,
		"api_url": "https://api.dandanplay.net",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("disable danmaku config: %d %s", rec.Code, rec.Body.String())
	}
	if got := decodeObject(t, rec.Body.Bytes()); got["enabled"] != false {
		t.Fatalf("expected enabled=false after explicit disable, got %v", got)
	}
}

func TestSTRM302ConfigOptionalEnabledAndClientBlacklistRoundTrip(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	rec := doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"enabled":             true,
		"read_disk_on_play":   true,
		"probe_concurrency":   3,
		"default_ttl_seconds": 300,
		"client_blacklist":    "Infuse, Kodi",
		"rules": []map[string]any{
			{
				"name":             "rule-one",
				"enabled":          true,
				"match_type":       "prefix",
				"match_pattern":    "https://example.com/a/",
				"mode":             "http_follow",
				"max_hops":         2,
				"client_blacklist": "vlc,potplayer",
			},
			{
				"name":             "rule-two",
				"enabled":          true,
				"match_type":       "prefix",
				"match_pattern":    "https://example.com/b/",
				"mode":             "http_follow",
				"max_hops":         2,
				"client_blacklist": "",
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save strm302 config: %d %s", rec.Code, rec.Body.String())
	}
	got := decodeObject(t, rec.Body.Bytes())
	if got["enabled"] != true {
		t.Fatalf("expected enabled=true, got %v", got)
	}
	if got["client_blacklist"] != "Infuse, Kodi" {
		t.Fatalf("global client_blacklist CSV roundtrip failed: %v", got["client_blacklist"])
	}
	rules := got["rules"].([]any)
	if len(rules) != 2 {
		t.Fatalf("expected 2 rules, got %v", rules)
	}
	ruleOne := rules[0].(map[string]any)
	if ruleOne["client_blacklist"] != "vlc,potplayer" {
		t.Fatalf("rule client_blacklist CSV roundtrip failed: %v", ruleOne)
	}
	ruleTwo := rules[1].(map[string]any)
	if v, ok := ruleTwo["client_blacklist"]; ok && v != "" {
		t.Fatalf("empty rule client_blacklist should stay empty, got %v", v)
	}

	// GET must return the persisted CSV values.
	got = decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/strm302/config", token, nil).Body.Bytes())
	if got["enabled"] != true || got["client_blacklist"] != "Infuse, Kodi" {
		t.Fatalf("GET after save mismatch: %v", got)
	}

	// Save the full payload back with `enabled` omitted and empty global/rule CSV.
	nextRules := got["rules"].([]any)
	nextRules[0].(map[string]any)["client_blacklist"] = ""
	rec = doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"enabled":             nil,
		"read_disk_on_play":   true,
		"probe_concurrency":   3,
		"default_ttl_seconds": 300,
		"client_blacklist":    "",
		"rules":               nextRules,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("explicit null enabled should 400, got %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"read_disk_on_play":   true,
		"probe_concurrency":   3,
		"default_ttl_seconds": 300,
		"client_blacklist":    "",
		"rules":               nextRules,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save strm302 config without enabled: %d %s", rec.Code, rec.Body.String())
	}
	got = decodeObject(t, rec.Body.Bytes())
	if got["enabled"] != true {
		t.Fatalf("omitting enabled must preserve true, got %v", got)
	}
	if v, ok := got["client_blacklist"]; ok && v != "" {
		t.Fatalf("global empty client_blacklist should roundtrip empty, got %v", v)
	}
	rules = got["rules"].([]any)
	if v, ok := rules[0].(map[string]any)["client_blacklist"]; ok && v != "" {
		t.Fatalf("emptied rule client_blacklist should roundtrip empty, got %v", v)
	}

	// Explicit disable still works through the same PUT.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"enabled":             false,
		"read_disk_on_play":   true,
		"probe_concurrency":   3,
		"default_ttl_seconds": 300,
		"rules": []map[string]any{
			{
				"name":          "rule-one",
				"enabled":       true,
				"match_type":    "prefix",
				"match_pattern": "https://example.com/a/",
				"mode":          "http_follow",
				"max_hops":      2,
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("disable strm302 config: %d %s", rec.Code, rec.Body.String())
	}
	if got := decodeObject(t, rec.Body.Bytes()); got["enabled"] != false {
		t.Fatalf("expected enabled=false, got %v", got)
	}

	// Malformed types are still rejected with a 400 that does not leak internals.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"enabled": "yes",
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "enabled") {
		t.Fatalf("non-boolean enabled should 400, got %d %s", rec.Code, rec.Body.String())
	}
}
