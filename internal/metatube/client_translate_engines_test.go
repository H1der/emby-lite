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
	"sync/atomic"
	"testing"
	"time"
)

func TestTranslateKeyedEnginesUseDirectPostAndNeverPutKeysInURL(t *testing.T) {
	ctx := context.Background()
	client := NewClient("https://metatube.example", "server-token", 5*time.Second)

	t.Run("baidu", func(t *testing.T) {
		const key = "baidu-direct-key"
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
			if values.Get("appid") != "app-id" || values.Get("q") != "hello" || values.Get("from") != "auto" || values.Get("to") != "zh" {
				t.Errorf("baidu form mismatch: %s", values.Encode())
			}
			if values.Has("key") {
				t.Errorf("baidu form must not contain a key field")
			}
			salt := values.Get("salt")
			sum := md5.Sum([]byte("app-id" + "hello" + salt + key))
			if salt == "" || values.Get("sign") != hex.EncodeToString(sum[:]) {
				t.Errorf("baidu signature mismatch: salt=%q sign=%q", salt, values.Get("sign"))
			}
			_, _ = w.Write([]byte(`{"trans_result":[{"dst":"你好"}]}`))
		}))
		defer srv.Close()
		got, err := client.Translate(ctx, TranslateRequest{
			Text:       "hello",
			Source:     "auto",
			Target:     "zh",
			Engine:     TranslationEngineBaidu,
			BaiduAppID: "app-id",
			BaiduKey:   key,
			BaiduURL:   srv.URL + "/api/trans/vip/translate",
		})
		if err != nil || got != "你好" {
			t.Fatalf("baidu direct translate: got %q err %v", got, err)
		}
	})

	t.Run("google", func(t *testing.T) {
		const key = "google-direct-key"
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
				t.Errorf("google JSON body leaked api key")
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("decode google body: %v", err)
			}
			if payload["q"] != "hello" || payload["target"] != "zh-CN" {
				t.Errorf("google payload mismatch: %v", payload)
			}
			_, _ = w.Write([]byte(`{"data":{"translations":[{"translatedText":"你好"}]}}`))
		}))
		defer srv.Close()
		got, err := client.Translate(ctx, TranslateRequest{
			Text:         "hello",
			Target:       "zh",
			Engine:       TranslationEngineGoogle,
			GoogleAPIKey: key,
			GoogleURL:    srv.URL + "/language/translate/v2",
		})
		if err != nil || got != "你好" {
			t.Fatalf("google direct translate: got %q err %v", got, err)
		}
	})

	t.Run("deepl", func(t *testing.T) {
		const key = "deepl-direct-key"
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
				t.Errorf("deepl JSON body leaked api key")
			}
			var payload struct {
				Text       []string `json:"text"`
				TargetLang string   `json:"target_lang"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("decode deepl body: %v", err)
			}
			if len(payload.Text) != 1 || payload.Text[0] != "hello" || payload.TargetLang != "ZH-HANS" {
				t.Errorf("deepl payload mismatch: %+v", payload)
			}
			_, _ = w.Write([]byte(`{"translations":[{"text":"你好"}]}`))
		}))
		defer srv.Close()
		got, err := client.Translate(ctx, TranslateRequest{
			Text:        "hello",
			Target:      "zh",
			Engine:      TranslationEngineDeepL,
			DeepLAPIKey: key,
			DeepLURL:    srv.URL + "/v2/translate",
		})
		if err != nil || got != "你好" {
			t.Fatalf("deepl direct translate: got %q err %v", got, err)
		}
	})

	t.Run("openai", func(t *testing.T) {
		const key = "openai-direct-key"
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
				t.Errorf("openai JSON body leaked api key")
			}
			var payload struct {
				Model    string              `json:"model"`
				Messages []map[string]string `json:"messages"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("decode openai body: %v", err)
			}
			if payload.Model != "gpt-test" || len(payload.Messages) == 0 {
				t.Errorf("openai payload mismatch: %+v", payload)
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"你好"}}]}`))
		}))
		defer srv.Close()
		got, err := client.Translate(ctx, TranslateRequest{
			Text:         "hello",
			Target:       "zh",
			Engine:       TranslationEngineOpenAI,
			OpenAIAPIKey: key,
			OpenAIURL:    srv.URL + "/v1",
			OpenAIModel:  "gpt-test",
		})
		if err != nil || got != "你好" {
			t.Fatalf("openai direct translate: got %q err %v", got, err)
		}
	})
}

func TestTranslateKeyedEnginesRejectRedirectsAndRedactErrors(t *testing.T) {
	ctx := context.Background()
	type engineCase struct {
		name    string
		key     string
		request func(baseURL, key string) TranslateRequest
	}
	cases := []engineCase{
		{
			name: "baidu",
			key:  "baidu+key/with space",
			request: func(baseURL, key string) TranslateRequest {
				return TranslateRequest{
					Text: "hello", Target: "zh", Engine: TranslationEngineBaidu,
					BaiduAppID: "app-id", BaiduKey: key, BaiduURL: baseURL + "/api/trans/vip/translate",
				}
			},
		},
		{
			name: "google",
			key:  "google+key/with space",
			request: func(baseURL, key string) TranslateRequest {
				return TranslateRequest{
					Text: "hello", Target: "zh", Engine: TranslationEngineGoogle,
					GoogleAPIKey: key, GoogleURL: baseURL + "/language/translate/v2",
				}
			},
		},
		{
			name: "deepl",
			key:  "deepl+key/with space",
			request: func(baseURL, key string) TranslateRequest {
				return TranslateRequest{
					Text: "hello", Target: "zh", Engine: TranslationEngineDeepL,
					DeepLAPIKey: key, DeepLURL: baseURL + "/v2/translate",
				}
			},
		},
		{
			name: "openai",
			key:  "openai+key/with space",
			request: func(baseURL, key string) TranslateRequest {
				return TranslateRequest{
					Text: "hello", Target: "zh", Engine: TranslationEngineOpenAI,
					OpenAIAPIKey: key, OpenAIURL: baseURL + "/v1", OpenAIModel: "gpt-test",
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+" redirect rejected", func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`"redirected"`))
			}))
			defer target.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/?api_key="+url.QueryEscape(tc.key), http.StatusFound)
			}))
			defer srv.Close()
			client := NewClient("https://metatube.example", "server-token", 5*time.Second)
			_, err := client.Translate(ctx, tc.request(srv.URL, tc.key))
			if err == nil {
				t.Fatalf("keyed translate redirect must be rejected")
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target reached")
			}
			if strings.Contains(err.Error(), tc.key) ||
				strings.Contains(err.Error(), url.QueryEscape(tc.key)) ||
				strings.Contains(err.Error(), url.PathEscape(tc.key)) {
				t.Fatalf("redirect error leaked api key: %v", err)
			}
		})

		t.Run(tc.name+" error redacted", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"bad key ` + tc.key + ` query ` + url.QueryEscape(tc.key) + ` path ` + url.PathEscape(tc.key) + `"}`))
			}))
			defer srv.Close()
			client := NewClient("https://metatube.example", "server-token", 5*time.Second)
			_, err := client.Translate(ctx, tc.request(srv.URL, tc.key))
			if err == nil {
				t.Fatalf("expected translate error")
			}
			if strings.Contains(err.Error(), tc.key) ||
				strings.Contains(err.Error(), url.QueryEscape(tc.key)) ||
				strings.Contains(err.Error(), url.PathEscape(tc.key)) {
				t.Fatalf("translate error leaked api key: %v", err)
			}
			if !strings.Contains(err.Error(), "[REDACTED]") {
				t.Fatalf("translate error should be redacted, got %v", err)
			}
		})
	}
}
