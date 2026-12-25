package metatube

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"emby-lite/internal/model"
	"emby-lite/internal/scraper"
)

var testPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func saveServiceTestConfig(t *testing.T, svc *Service, cfg Config) {
	t.Helper()
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
}

func TestServiceConnectionTokenPolicy(t *testing.T) {
	var mu sync.Mutex
	var lastAuth string
	var providerCalls int
	record := func(r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		providerCalls++
		mu.Unlock()
	}
	providerBody := `{"data":{"movie_providers":{"JavBus":"http://javbus"},"actor_providers":{"JavDB":"http://javdb"}}}`

	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/providers":
			record(r)
			_, _ = w.Write([]byte(providerBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer serverA.Close()
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/providers":
			record(r)
			_, _ = w.Write([]byte(providerBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer serverB.Close()

	svc, _ := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = serverA.URL
	cfg.Token = "stored-token"
	cfg.Timeout = 5
	saveServiceTestConfig(t, svc, cfg)

	ctx := context.Background()
	run := func(name, serverURL, token string, clear bool, wantAuth string) []Provider {
		t.Helper()
		mu.Lock()
		lastAuth = ""
		providerCalls = 0
		mu.Unlock()
		providers, err := svc.TestConnection(ctx, serverURL, token, clear)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mu.Lock()
		gotAuth := lastAuth
		calls := providerCalls
		mu.Unlock()
		if calls == 0 {
			t.Fatalf("%s: providers endpoint was not called", name)
		}
		if gotAuth != wantAuth {
			t.Fatalf("%s: Authorization = %q, want %q", name, gotAuth, wantAuth)
		}
		return providers
	}

	providers := run("same origin empty token", serverA.URL, "", false, "Bearer stored-token")
	movieFound := false
	for _, provider := range providers {
		if provider.Type != "" && provider.Type != "movie" {
			t.Fatalf("actor provider leaked into movie provider list: %+v", provider)
		}
		if provider.ID == "JavBus" && provider.Type == "movie" {
			movieFound = true
		}
		if provider.ID == "JavDB" {
			t.Fatalf("actor JavDB must be filtered out: %+v", provider)
		}
	}
	if !movieFound {
		t.Fatalf("grouped movie providers were not expanded: %+v", providers)
	}
	run("same origin masked token", serverA.URL, MaskedSecret, false, "Bearer stored-token")
	run("same origin clear token", serverA.URL, "", true, "")
	run("stored server url", "", "", false, "Bearer stored-token")
	run("cross origin empty token", serverB.URL, "", false, "")
	run("cross origin explicit token", serverB.URL, "new-token", false, "Bearer new-token")
}

func TestServiceSavePublicConfigTokenPolicy(t *testing.T) {
	svc, _ := openMetaTubeTestEnv(t)
	base := DefaultConfig()
	base.Enabled = true
	base.ServerURL = "http://example.com"
	base.Token = "stored-token"
	base.Timeout = 10
	saveServiceTestConfig(t, svc, base)

	// Same origin with an explicit default port is allowed to keep the token.
	saved, err := svc.SavePublicConfig(PublicConfig{
		Enabled:   true,
		ServerURL: "http://example.com:80",
		Token:     MaskedSecret,
		Timeout:   10,
	})
	if err != nil {
		t.Fatalf("same origin save: %v", err)
	}
	if !saved.HasToken || svc.Config().Token != "stored-token" {
		t.Fatalf("same origin token should be preserved: %+v", saved)
	}

	// Prefix-confusable host is cross-origin and must not reuse the token.
	if _, err := svc.SavePublicConfig(PublicConfig{
		Enabled:   true,
		ServerURL: "http://example.com.evil",
		Token:     MaskedSecret,
		Timeout:   10,
	}); err == nil || !strings.Contains(err.Error(), "不同源") {
		t.Fatalf("expected cross-origin error, got %v", err)
	}
	if cfg := svc.Config(); cfg.ServerURL != "http://example.com:80" || cfg.Token != "stored-token" {
		t.Fatalf("rejected cross-origin save changed config: %+v", cfg)
	}

	// Cross-origin with a freshly supplied token is allowed.
	saved, err = svc.SavePublicConfig(PublicConfig{
		Enabled:   true,
		ServerURL: "https://other.example",
		Token:     "new-token",
		Timeout:   10,
	})
	if err != nil {
		t.Fatalf("cross origin explicit token save: %v", err)
	}
	if !saved.HasToken || svc.Config().Token != "new-token" {
		t.Fatalf("new token was not saved: %+v", saved)
	}

	// Explicit clear across origins is allowed.
	saved, err = svc.SavePublicConfig(PublicConfig{
		Enabled:    true,
		ServerURL:  "http://third.example",
		Token:      MaskedSecret,
		ClearToken: true,
		Timeout:    10,
	})
	if err != nil {
		t.Fatalf("cross origin clear token save: %v", err)
	}
	if saved.HasToken || svc.Config().Token != "" {
		t.Fatalf("token was not cleared: %+v", saved)
	}

	// Optional enabled pointer is applied atomically with the config patch.
	enabled := true
	saved, err = svc.SavePublicConfig(PublicConfig{
		Enabled:   false,
		ServerURL: "http://third.example",
		Timeout:   10,
	}, &enabled)
	if err != nil {
		t.Fatalf("atomic enable save: %v", err)
	}
	if !saved.Enabled || !svc.Enabled() {
		t.Fatalf("atomic enabled=true was not applied: %+v", saved)
	}
	enabled = false
	saved, err = svc.SavePublicConfig(PublicConfig{
		Enabled:   true,
		ServerURL: "http://third.example",
		Timeout:   10,
	}, &enabled)
	if err != nil {
		t.Fatalf("atomic disable save: %v", err)
	}
	if saved.Enabled || svc.Enabled() {
		t.Fatalf("atomic enabled=false was not applied: %+v", saved)
	}
}

func TestServiceSearchProviderFilterQueriesEachProvider(t *testing.T) {
	var mu sync.Mutex
	var queried []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/movies/search" {
			http.NotFound(w, r)
			return
		}
		provider := r.URL.Query().Get("provider")
		mu.Lock()
		queried = append(queried, provider)
		mu.Unlock()
		switch provider {
		case "A":
			_, _ = w.Write([]byte(`{"movies":[{"provider":"A","id":"a1","title":"A Movie","number":"A-1"}]}`))
		case "B":
			_, _ = w.Write([]byte(`{"movies":[{"provider":"B","id":"b1","title":"B Movie","number":"B-1"}]}`))
		default:
			_, _ = w.Write([]byte(`{"movies":[]}`))
		}
	}))
	defer srv.Close()

	svc, _ := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = srv.URL
	cfg.Timeout = 5
	cfg.EnableMovieProviderFilter = true
	cfg.MovieProviderFilter = []string{"B", "A"}
	cfg.EnableFallback = false
	saveServiceTestConfig(t, svc, cfg)

	provider := NewProvider(svc)
	results, err := provider.Search(context.Background(), scraper.MetadataSearchRequest{
		Query:    "query",
		ItemType: "Movie",
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %+v", results)
	}
	if results[0].ProviderItemID != "B:b1" || results[1].ProviderItemID != "A:a1" {
		t.Fatalf("provider filter ordering mismatch: %+v", results)
	}
	mu.Lock()
	gotQueried := append([]string(nil), queried...)
	mu.Unlock()
	if len(gotQueried) != 2 || gotQueried[0] != "B" || gotQueried[1] != "A" {
		t.Fatalf("expected one request per provider [B A], got %v", gotQueried)
	}
	for _, value := range gotQueried {
		if strings.Contains(value, ",") {
			t.Fatalf("providers must not be joined into one query parameter: %q", value)
		}
	}
}

func TestServiceItemTypeValidation(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/movies/search" {
			hits++
			_, _ = w.Write([]byte(`{"movies":[]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	svc, _ := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = srv.URL
	cfg.Timeout = 5
	saveServiceTestConfig(t, svc, cfg)

	provider := NewProvider(svc)
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		itemType string
		wantErr  bool
	}{
		{name: "empty", itemType: ""},
		{name: "movie lowercase", itemType: "movie"},
		{name: "movie mixed case", itemType: "Movie"},
		{name: "series", itemType: "Series", wantErr: true},
		{name: "episode", itemType: "Episode", wantErr: true},
		{name: "boxset", itemType: "BoxSet", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits = 0
			_, err := provider.Search(ctx, scraper.MetadataSearchRequest{Query: "q", ItemType: tc.itemType})
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "仅支持 Movie") {
					t.Fatalf("expected unsupported type error, got %v", err)
				}
				if hits != 0 {
					t.Fatalf("unsupported item type must not hit upstream, hits=%d", hits)
				}
				return
			}
			if err != nil {
				t.Fatalf("search failed for supported type %q: %v", tc.itemType, err)
			}
		})
	}

	hits = 0
	if _, err := provider.Fetch(ctx, scraper.MetadataFetchRequest{
		ProviderItemID: "avmoo:m1",
		ItemType:       "Series",
	}); err == nil || !strings.Contains(err.Error(), "仅支持 Movie") {
		t.Fatalf("expected fetch unsupported type error, got %v", err)
	}
	if hits != 0 {
		t.Fatalf("unsupported fetch must not hit upstream, hits=%d", hits)
	}
}

func TestServiceTranslateCurrentEngineCredentialsAndErrorRedaction(t *testing.T) {
	ctx := context.Background()

	t.Run("google-free uses keyless upstream GET", func(t *testing.T) {
		var gotQuery url.Values
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/translate" {
				t.Errorf("unexpected translate upstream request %s %s", r.Method, r.URL.Path)
			}
			gotQuery = r.URL.Query()
			_, _ = w.Write([]byte(`"你好"`))
		}))
		defer srv.Close()
		svc, _ := openMetaTubeTestEnv(t)
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.ServerURL = srv.URL
		cfg.Token = "server-token"
		cfg.Timeout = 5
		cfg.TranslationEngine = TranslationEngineGoogleFree
		cfg.BaiduAppID = "unused-app"
		cfg.BaiduKey = "unused-baidu-secret"
		cfg.GoogleAPIKey = "unused-google-secret"
		cfg.DeepLAPIKey = "unused-deepl-secret"
		cfg.OpenAIAPIKey = "unused-openai-secret"
		saveServiceTestConfig(t, svc, cfg)
		runtimeCfg := svc.Config()
		got, err := svc.translate(ctx, runtimeCfg, svc.clientFromConfig(runtimeCfg), "hello", "zh")
		if err != nil || got != "你好" {
			t.Fatalf("google-free translate: got %q err %v", got, err)
		}
		for key, want := range map[string]string{"q": "hello", "from": "auto", "to": "zh", "engine": "googlefree"} {
			if gotQuery.Get(key) != want {
				t.Fatalf("google-free query %s = %q, want %q (query=%s)", key, gotQuery.Get(key), want, gotQuery.Encode())
			}
		}
		for key := range gotQuery {
			lower := strings.ToLower(key)
			if strings.Contains(lower, "key") || strings.Contains(lower, "token") || strings.Contains(lower, "secret") {
				t.Fatalf("google-free translate query leaked credential parameter %s: %s", key, gotQuery.Encode())
			}
		}
		if strings.Contains(gotQuery.Encode(), "unused-") {
			t.Fatalf("google-free translate query leaked configured keys: %s", gotQuery.Encode())
		}
	})

	t.Run("openai posts JSON directly with header key", func(t *testing.T) {
		const key = "openai-service-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
				t.Errorf("unexpected openai request %s %s", r.Method, r.URL.Path)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("openai direct request must not have a query string: %q", r.URL.RawQuery)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer "+key {
				t.Errorf("OpenAI Authorization = %q", got)
			}
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), key) {
				t.Errorf("openai body leaked api key")
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"你好"}}]}`))
		}))
		defer srv.Close()
		svc, _ := openMetaTubeTestEnv(t)
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.ServerURL = "https://metatube.example"
		cfg.Timeout = 5
		cfg.TranslationEngine = TranslationEngineOpenAI
		cfg.OpenAIAPIKey = key
		cfg.OpenAIURL = srv.URL + "/v1"
		cfg.OpenAIModel = "gpt-test"
		saveServiceTestConfig(t, svc, cfg)
		runtimeCfg := svc.Config()
		got, err := svc.translate(ctx, runtimeCfg, svc.clientFromConfig(runtimeCfg), "hello", "zh")
		if err != nil || got != "你好" {
			t.Fatalf("openai direct translate: got %q err %v", got, err)
		}
	})

	t.Run("baidu posts form directly and redacts errors", func(t *testing.T) {
		const key = "baidu-service-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/trans/vip/translate" {
				t.Errorf("unexpected baidu request %s %s", r.Method, r.URL.Path)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("baidu direct request must not have a query string: %q", r.URL.RawQuery)
			}
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), key) {
				t.Errorf("baidu form body leaked api key")
			}
			values, err := url.ParseQuery(string(body))
			if err != nil {
				t.Errorf("parse baidu form: %v", err)
			}
			if values.Get("appid") != "baidu-app" || values.Get("q") != "fail" || values.Get("to") != "zh" {
				t.Errorf("baidu form mismatch: %s", values.Encode())
			}
			if values.Has("key") {
				t.Errorf("baidu form must not contain a key field")
			}
			salt := values.Get("salt")
			sum := md5.Sum([]byte("baidu-app" + "fail" + salt + key))
			if salt == "" || values.Get("sign") != hex.EncodeToString(sum[:]) {
				t.Errorf("baidu signature mismatch: salt=%q sign=%q", salt, values.Get("sign"))
			}
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream rejected key ` + key + `"}`))
		}))
		defer srv.Close()
		svc, _ := openMetaTubeTestEnv(t)
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.ServerURL = "https://metatube.example"
		cfg.Timeout = 5
		cfg.TranslationEngine = TranslationEngineBaidu
		cfg.BaiduAppID = "baidu-app"
		cfg.BaiduKey = key
		cfg.BaiduURL = srv.URL + "/api/trans/vip/translate"
		saveServiceTestConfig(t, svc, cfg)
		runtimeCfg := svc.Config()
		_, err := svc.translate(ctx, runtimeCfg, svc.clientFromConfig(runtimeCfg), "fail", "zh")
		if err == nil {
			t.Fatalf("expected baidu translate failure")
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("translate error leaked api key: %v", err)
		}
		if !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("translate error should be redacted, got %v", err)
		}
	})

	t.Run("google posts JSON directly with header key", func(t *testing.T) {
		const key = "google-service-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/language/translate/v2" {
				t.Errorf("unexpected google request %s %s", r.Method, r.URL.Path)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("google direct request must not have a query string: %q", r.URL.RawQuery)
			}
			if got := r.Header.Get("X-Goog-Api-Key"); got != key {
				t.Errorf("X-Goog-Api-Key = %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("unexpected Authorization header: %q", got)
			}
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), key) {
				t.Errorf("google body leaked api key")
			}
			_, _ = w.Write([]byte(`{"data":{"translations":[{"translatedText":"你好"}]}}`))
		}))
		defer srv.Close()
		svc, _ := openMetaTubeTestEnv(t)
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.ServerURL = "https://metatube.example"
		cfg.Timeout = 5
		cfg.TranslationEngine = TranslationEngineGoogle
		cfg.GoogleAPIKey = key
		cfg.GoogleURL = srv.URL + "/language/translate/v2"
		saveServiceTestConfig(t, svc, cfg)
		runtimeCfg := svc.Config()
		got, err := svc.translate(ctx, runtimeCfg, svc.clientFromConfig(runtimeCfg), "hello", "zh")
		if err != nil || got != "你好" {
			t.Fatalf("google direct translate: got %q err %v", got, err)
		}
	})

	t.Run("deepl posts JSON directly with header key", func(t *testing.T) {
		const key = "deepl-service-secret"
		wantAuth := "De" + "epL-Auth-Key " + key
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v2/translate" {
				t.Errorf("unexpected deepl request %s %s", r.Method, r.URL.Path)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("deepl direct request must not have a query string: %q", r.URL.RawQuery)
			}
			if got := r.Header.Get("Authorization"); got != wantAuth {
				t.Errorf("DeepL Authorization = %q, want %q", got, wantAuth)
			}
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), key) {
				t.Errorf("deepl body leaked api key")
			}
			_, _ = w.Write([]byte(`{"translations":[{"text":"你好"}]}`))
		}))
		defer srv.Close()
		svc, _ := openMetaTubeTestEnv(t)
		cfg := DefaultConfig()
		cfg.Enabled = true
		cfg.ServerURL = "https://metatube.example"
		cfg.Timeout = 5
		cfg.TranslationEngine = TranslationEngineDeepL
		cfg.DeepLAPIKey = key
		cfg.DeepLURL = srv.URL + "/v2/translate"
		saveServiceTestConfig(t, svc, cfg)
		runtimeCfg := svc.Config()
		got, err := svc.translate(ctx, runtimeCfg, svc.clientFromConfig(runtimeCfg), "hello", "zh")
		if err != nil || got != "你好" {
			t.Fatalf("deepl direct translate: got %q err %v", got, err)
		}
	})
}

func TestFetchImagesBadgeQueryOnlyWhenEnabled(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/images/") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPNG)
	}))
	defer srv.Close()

	lastQuery := func() url.Values {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(queries) == 0 {
			t.Fatalf("no image request recorded")
		}
		return queries[len(queries)-1]
	}

	svc, _ := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = srv.URL
	cfg.Timeout = 5
	cfg.EnableBadges = true
	cfg.BadgeURL = "http://badge.local/b.png"
	cfg.PrimaryImageRatio = 0
	saveServiceTestConfig(t, svc, cfg)

	provider := NewProvider(svc)
	ctx := context.Background()
	images, err := provider.FetchImages(ctx, scraper.ProviderImageRequest{
		ProviderItemID: "avmoo:m1",
		Kind:           "primary",
	})
	if err != nil {
		t.Fatalf("fetch images with badge: %v", err)
	}
	if len(images) != 1 || images[0].ContentType != "image/png" || len(images[0].Data) == 0 {
		t.Fatalf("unexpected image result: %+v", images)
	}
	if got := lastQuery().Get("badge"); got != "http://badge.local/b.png" {
		t.Fatalf("badge query = %q, want badge URL", got)
	}

	cfg.EnableBadges = false
	saveServiceTestConfig(t, svc, cfg)
	images, err = provider.FetchImages(ctx, scraper.ProviderImageRequest{
		ProviderItemID: "avmoo:m1",
		Kind:           "primary",
		BadgeURL:       "http://request.local/badge.png",
	})
	if err != nil {
		t.Fatalf("fetch images without badge: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("expected image without badge, got %+v", images)
	}
	if lastQuery().Has("badge") {
		t.Fatalf("disabled badges must not send badge query: %s", lastQuery().Encode())
	}
}

func TestRefreshActorExactMatchDetailsAndNullProviderIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/actors/search":
			switch r.URL.Query().Get("q") {
			case "NoMatch":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"x1","name":"Someone Else"}]}`))
			case "Ambiguous":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"a1","name":"Ambiguous"},{"provider":"avmoo","id":"a2","name":"Ambiguous"}]}`))
			case "Ally":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"a1","name":"Alice","aliases":["Ally"]}]}`))
			case "Bob":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"b1","name":"Bob"}]}`))
			case "NullRef":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"n1","name":"NullRef"}]}`))
			default:
				_, _ = w.Write([]byte(`{"actors":[]}`))
			}
		case "/v1/actors/avmoo/a1":
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"a1","name":"Alice","overview":"bio","birthday":"1990-02-03","nationality":"Japan","images":[]}}`))
		case "/v1/actors/avmoo/b1":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"detail failed"}`))
		case "/v1/actors/avmoo/n1":
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"n1","name":"NullRef","overview":"null bio","birthday":"1988-04-05","nationality":"Korea"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = srv.URL
	cfg.Timeout = 5
	saveServiceTestConfig(t, svc, cfg)

	createPerson := func(id, name, pids string) {
		t.Helper()
		if err := db.Gorm.Create(&model.Person{
			ID:              id,
			Name:            name,
			ProviderIDsJSON: pids,
		}).Error; err != nil {
			t.Fatalf("create person %s: %v", id, err)
		}
	}
	loadPerson := func(id string) model.Person {
		t.Helper()
		var person model.Person
		if err := db.Gorm.Where("id = ?", id).First(&person).Error; err != nil {
			t.Fatalf("load person %s: %v", id, err)
		}
		return person
	}
	createPerson("p-nomatch", "NoMatch", "")
	createPerson("p-ambiguous", "Ambiguous", "")
	createPerson("p-bob", "Bob", "")
	createPerson("p-ally", "Ally", "")
	createPerson("p-null", "NullRef", "null")
	createPerson("p-ref", "RefPerson", `{"MetaTube":"avmoo:a1"}`)

	ctx := context.Background()
	for _, tc := range []struct {
		name string
		id   string
	}{
		{name: "no exact match", id: "p-nomatch"},
		{name: "ambiguous exact match", id: "p-ambiguous"},
		{name: "detail fetch failure", id: "p-bob"},
	} {
		updated, _ := svc.RefreshActor(ctx, tc.id, true)
		if updated {
			t.Fatalf("%s: person must not be updated", tc.name)
		}
		person := loadPerson(tc.id)
		if person.Overview != "" || person.PremiereDate != "" || person.ProductionLocationsJSON != "" {
			t.Fatalf("%s: partial metadata was written: %+v", tc.name, person)
		}
		if tc.id == "p-bob" && person.ProviderIDsJSON != "" {
			t.Fatalf("detail failure wrote provider ids: %q", person.ProviderIDsJSON)
		}
	}

	updated, err := svc.RefreshActor(ctx, "p-ally", true)
	if err != nil || !updated {
		t.Fatalf("unique alias refresh: updated=%v err=%v", updated, err)
	}
	ally := loadPerson("p-ally")
	if ally.Overview != "bio" || ally.PremiereDate != "1990-02-03" {
		t.Fatalf("actor details not applied: %+v", ally)
	}
	var allyLocations []string
	if err := json.Unmarshal([]byte(ally.ProductionLocationsJSON), &allyLocations); err != nil || len(allyLocations) != 1 || allyLocations[0] != "Japan" {
		t.Fatalf("production locations not mapped from nationality: %q err=%v", ally.ProductionLocationsJSON, err)
	}
	var allyPids map[string]string
	if err := json.Unmarshal([]byte(ally.ProviderIDsJSON), &allyPids); err != nil || allyPids["MetaTube"] != "avmoo:a1" {
		t.Fatalf("actor provider id not written: %q err=%v", ally.ProviderIDsJSON, err)
	}

	updated, err = svc.RefreshActor(ctx, "p-null", true)
	if err != nil || !updated {
		t.Fatalf("null provider ids refresh: updated=%v err=%v", updated, err)
	}
	nullPerson := loadPerson("p-null")
	var nullPids map[string]string
	if err := json.Unmarshal([]byte(nullPerson.ProviderIDsJSON), &nullPids); err != nil || nullPids["MetaTube"] != "avmoo:n1" {
		t.Fatalf("null provider_ids_json was not safely replaced: %q err=%v", nullPerson.ProviderIDsJSON, err)
	}
	if nullPerson.Overview != "null bio" || nullPerson.PremiereDate != "1988-04-05" {
		t.Fatalf("null provider ids actor details mismatch: %+v", nullPerson)
	}
	if !strings.Contains(nullPerson.ProductionLocationsJSON, "Korea") {
		t.Fatalf("null provider ids nationality not mapped: %q", nullPerson.ProductionLocationsJSON)
	}

	updated, err = svc.RefreshActor(ctx, "p-ref", true)
	if err != nil || !updated {
		t.Fatalf("reliable metatube id refresh: updated=%v err=%v", updated, err)
	}
	refPerson := loadPerson("p-ref")
	if refPerson.Overview != "bio" || refPerson.PremiereDate != "1990-02-03" {
		t.Fatalf("reliable metatube id details not applied: %+v", refPerson)
	}
}

func TestActorAvatarSameOriginSSRFAndImageValidation(t *testing.T) {
	var extMu sync.Mutex
	externalHits := 0
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		extMu.Lock()
		externalHits++
		extMu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPNG)
	}))
	defer external.Close()

	var authMu sync.Mutex
	authByPath := make(map[string]string)
	same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		authByPath[r.URL.Path] = r.Header.Get("Authorization")
		authMu.Unlock()
		switch r.URL.Path {
		case "/avatar.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNG)
		case "/redirect":
			http.Redirect(w, r, "/avatar.png", http.StatusFound)
		case "/redirect-external":
			http.Redirect(w, r, external.URL+"/leak.png", http.StatusFound)
		case "/text":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>not an image</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer same.Close()
	authFor := func(path string) string {
		authMu.Lock()
		defer authMu.Unlock()
		return authByPath[path]
	}

	svc, _ := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = same.URL
	cfg.Token = "avatar-token"
	cfg.Timeout = 5
	ctx := context.Background()

	path, err := svc.downloadActorAvatar(ctx, cfg, "p1", same.URL+"/avatar.png")
	if err != nil || path == "" {
		t.Fatalf("same-origin avatar download: path=%q err=%v", path, err)
	}
	if got := authFor("/avatar.png"); got != "Bearer avatar-token" {
		t.Fatalf("same-origin avatar Authorization = %q", got)
	}

	if path, err := svc.downloadActorAvatar(ctx, cfg, "p-rel", "/avatar.png"); err != nil || path == "" {
		t.Fatalf("relative same-origin avatar download: path=%q err=%v", path, err)
	}

	path, err = svc.downloadActorAvatar(ctx, cfg, "p2", same.URL+"/redirect")
	if err != nil || path == "" {
		t.Fatalf("same-origin redirect download: path=%q err=%v", path, err)
	}
	if got := authFor("/avatar.png"); got != "Bearer avatar-token" {
		t.Fatalf("same-origin redirect Authorization = %q", got)
	}

	extMu.Lock()
	hitsBefore := externalHits
	extMu.Unlock()
	if _, err := svc.downloadActorAvatar(ctx, cfg, "p3", external.URL+"/leak.png"); err == nil {
		t.Fatalf("cross-origin loopback avatar URL must be rejected")
	}
	extMu.Lock()
	if externalHits != hitsBefore {
		t.Fatalf("rejected cross-origin avatar request reached upstream")
	}
	extMu.Unlock()

	if _, err := svc.downloadActorAvatar(ctx, cfg, "p4", same.URL+"/redirect-external"); err == nil {
		t.Fatalf("cross-origin redirect must be rejected")
	}
	extMu.Lock()
	if externalHits != hitsBefore {
		t.Fatalf("rejected cross-origin redirect reached upstream")
	}
	extMu.Unlock()

	if _, err := svc.downloadActorAvatar(ctx, cfg, "p5", "file:///etc/passwd"); err == nil {
		t.Fatalf("non-http avatar scheme must be rejected")
	}
	if _, err := svc.downloadActorAvatar(ctx, cfg, "p6", same.URL+"/text"); err == nil || !strings.Contains(err.Error(), "unexpected content type") {
		t.Fatalf("non-image response should fail validation, got %v", err)
	}

	if sameOriginURL("http://a.com/x", "http://a.com.evil/x") {
		t.Fatalf("prefix-confusable host must not be same origin")
	}
	if !sameOriginURL("http://a.com", "http://a.com:80") {
		t.Fatalf("default http port should normalize to same origin")
	}
	if sameOriginURL("https://a.com", "http://a.com") {
		t.Fatalf("different schemes must not be same origin")
	}
}
