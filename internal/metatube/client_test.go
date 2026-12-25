package metatube

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientEndpoints(t *testing.T) {
	const token = "token-123"
	imageBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("unexpected Authorization header: %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/providers":
			_, _ = w.Write([]byte(`[{"id":"avmoo","name":"AVMOO"},{"id":"airav"},{"id":"custom","name":"Custom","type":"movie"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/movies/search":
			q := r.URL.Query()
			if q.Get("q") != "IPX-123" || q.Get("provider") != "avmoo" || q.Get("fallback") != "false" || q.Get("lang") != "zh" {
				t.Errorf("unexpected search query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"movies":[{
				"provider":"avmoo","id":"m1","number":"IPX-123","title":"Title","title_alias":"Alias",
				"series":"Series","maker":"Maker","label":"Label","director":"Dir",
				"genres":["剧情",{"name":"Drama"},"Drama"],
				"actors":["Alice",{"name":"Bob","id":"b1"}],
				"summary":"summary","rating":4.5,"runtime":120,"release_date":"2020-01-02",
				"cover":"http://img/cover.jpg","thumb":"http://img/thumb.jpg"
			}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/movies/avmoo/m1":
			_, _ = w.Write([]byte(`{"data":{"provider":"avmoo","id":"m1","number":"IPX-123","title":"Title","summary":"sum"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/movies/avmoo/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/actors/search":
			q := r.URL.Query()
			if q.Get("q") != "Alice" || q.Get("provider") != "avmoo" {
				t.Errorf("unexpected actor search query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"a1","name":"Alice","aliases":["A","Ali"],"images":["http://img/a.jpg"],"summary":"s","premiere_date":"1990-01-01","birthday":"1990-02-03","nationality":"Japan","production_locations":["Japan"]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/actors/avmoo/a1":
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"a1","name":"Alice","overview":"bio"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/images/primary/avmoo/m1":
			if got := r.Header.Get("Accept"); got != "*/*" {
				t.Errorf("unexpected image Accept header: %q", got)
			}
			q := r.URL.Query()
			if q.Get("ratio") != "1.5" || q.Get("pos") != "2" || q.Get("auto") != "true" ||
				q.Get("badge") != "http://badge/x.png" || q.Get("quality") != "85" || q.Get("url") != "http://x/y.jpg" {
				t.Errorf("unexpected image query: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(imageBytes)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/translate":
			q := r.URL.Query()
			if q.Get("q") != "hello" || q.Get("from") != "auto" || q.Get("to") != "zh" || q.Get("engine") != "googlefree" {
				t.Errorf("unexpected translate query: %s", r.URL.RawQuery)
			}
			for _, forbidden := range []string{"baidu-app-id", "baidu-app-key", "baidu-url", "google-api-key", "google-api-url", "deepl-api-key", "deepl-api-url", "openai-api-key", "openai-api-url", "openai-model"} {
				if q.Has(forbidden) {
					t.Errorf("translate query leaked keyed engine parameter %s: %s", forbidden, r.URL.RawQuery)
				}
			}
			_, _ = w.Write([]byte(`{"text":"你好世界"}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	client := NewClient(server.URL+"/", token, 5*time.Second)
	if client.BaseURL() != server.URL {
		t.Fatalf("BaseURL() = %q, want %q", client.BaseURL(), server.URL)
	}

	if err := client.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := client.TestConnection(ctx); err != nil {
		t.Fatalf("TestConnection: %v", err)
	}

	providers, err := client.ListProviders(ctx)
	if err != nil {
		t.Fatalf("ListProviders: %v", err)
	}
	if len(providers) != 3 {
		t.Fatalf("expected 3 providers, got %+v", providers)
	}
	if providers[0].ID != "avmoo" || providers[0].Name != "AVMOO" || providers[1].DisplayName() != "airav" ||
		providers[2].Type != "movie" || providers[2].DisplayName() != "Custom" {
		t.Fatalf("unexpected providers: %+v", providers)
	}

	fallback := false
	movies, err := client.SearchMovies(ctx, "IPX-123", &MovieSearchOptions{Provider: "avmoo", Fallback: &fallback, Language: "zh"})
	if err != nil {
		t.Fatalf("SearchMovies: %v", err)
	}
	if len(movies) != 1 {
		t.Fatalf("expected 1 movie, got %+v", movies)
	}
	m := movies[0]
	if m.Provider != "avmoo" || m.ID != "m1" || m.Title != "Title" || m.TitleAlias != "Alias" || m.Series != "Series" ||
		m.Maker != "Maker" || m.Label != "Label" || m.Director != "Dir" || m.Summary != "summary" ||
		m.Rating != 4.5 || m.Runtime != 120 || m.ReleaseDate != "2020-01-02" || m.Cover != "http://img/cover.jpg" {
		t.Fatalf("unexpected movie fields: %+v", m)
	}
	if len(m.Genres) != 3 || m.Genres[0] != "剧情" || m.Genres[1] != "Drama" {
		t.Fatalf("unexpected genres: %#v", m.Genres)
	}
	if len(m.Actors) != 2 || m.Actors[0].Name != "Alice" || m.Actors[1].Name != "Bob" || m.Actors[1].ID != "b1" {
		t.Fatalf("unexpected actors: %+v", m.Actors)
	}

	detail, err := client.GetMovie(ctx, "avmoo", "m1")
	if err != nil {
		t.Fatalf("GetMovie: %v", err)
	}
	if detail.ID != "m1" || detail.Title != "Title" || detail.Summary != "sum" {
		t.Fatalf("unexpected movie detail: %+v", detail)
	}

	if _, err := client.GetMovie(ctx, "avmoo", "missing"); err == nil {
		t.Fatalf("expected error for 404 movie")
	} else {
		if !IsNotFound(err) {
			t.Fatalf("expected IsNotFound true, got %v", err)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
			t.Fatalf("expected APIError 404, got %v", err)
		}
		if !strings.Contains(err.Error(), "status 404") {
			t.Fatalf("unexpected error text: %v", err)
		}
	}
	if IsNotFound(errors.New("other")) {
		t.Fatalf("IsNotFound should be false for generic errors")
	}

	actors, err := client.SearchActors(ctx, "Alice", "avmoo")
	if err != nil {
		t.Fatalf("SearchActors: %v", err)
	}
	if len(actors) != 1 || actors[0].Name != "Alice" || actors[0].Provider != "avmoo" ||
		len(actors[0].Aliases) != 2 || actors[0].PremiereDate != "1990-01-01" ||
		len(actors[0].ProductionLocations) != 1 || actors[0].ProductionLocations[0] != "Japan" ||
		actors[0].Birthday != "1990-02-03" || actors[0].Nationality != "Japan" {
		t.Fatalf("unexpected actors: %+v", actors)
	}
	actorDetail, err := client.GetActor(ctx, "avmoo", "a1")
	if err != nil {
		t.Fatalf("GetActor: %v", err)
	}
	if actorDetail.Name != "Alice" || actorDetail.Overview != "bio" {
		t.Fatalf("unexpected actor detail: %+v", actorDetail)
	}

	ratio := 1.5
	pos := 2
	auto := true
	badge := "http://badge/x.png"
	img, err := client.DownloadImage(ctx, ImageRequest{
		Kind: "PRIMARY", Provider: "avmoo", ID: "m1",
		Ratio: &ratio, Pos: &pos, Auto: &auto, Badge: badge, Quality: 85, URL: "http://x/y.jpg",
	})
	if err != nil {
		t.Fatalf("DownloadImage: %v", err)
	}
	if !bytes.Equal(img, imageBytes) {
		t.Fatalf("unexpected image bytes: %v", img)
	}
	if _, err := client.DownloadImage(ctx, ImageRequest{Kind: "fanart", Provider: "avmoo", ID: "m1"}); err == nil {
		t.Fatalf("expected invalid kind error")
	}
	if _, err := client.DownloadImage(ctx, ImageRequest{Kind: "thumb", Provider: "avmoo"}); err == nil {
		t.Fatalf("expected missing id error")
	}

	translated, err := client.Translate(ctx, TranslateRequest{
		Text: "hello", Target: "zh", Engine: "google-free",
		BaiduKey: "should-not-leak", OpenAIAPIKey: "should-not-leak",
	})
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if translated != "你好世界" {
		t.Fatalf("Translate = %q", translated)
	}
	empty, err := client.Translate(ctx, TranslateRequest{Text: "   "})
	if err != nil || empty != "" {
		t.Fatalf("empty translate = %q, %v", empty, err)
	}

	if _, err := client.GetMovie(ctx, "", "m1"); err == nil {
		t.Fatalf("expected GetMovie validation error")
	}
	if _, err := client.GetActor(ctx, "avmoo", ""); err == nil {
		t.Fatalf("expected GetActor validation error")
	}
}

func TestClientEmptyBaseURLAndTimeout(t *testing.T) {
	ctx := context.Background()
	if err := NewClient("", "tok", 0).Health(ctx); err == nil || !strings.Contains(err.Error(), "server url is empty") {
		t.Fatalf("expected empty base URL error, got %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "", 50*time.Millisecond)
	if err := client.Health(ctx); err == nil {
		t.Fatalf("expected timeout error")
	}
}

func TestDecodeHelpers(t *testing.T) {
	// Providers as a map keyed by ID, with mixed string/object values.
	providers, err := decodeProviders([]byte(`{"avmoo":"AVMOO","airav":{"name":"Airav","type":"movie"},"dmm":{"id":"dmm","name":"DMM"}}`))
	if err != nil {
		t.Fatalf("decodeProviders map: %v", err)
	}
	if len(providers) != 3 || providers[0].ID != "airav" || providers[0].Name != "Airav" ||
		providers[1].ID != "avmoo" || providers[1].Name != "AVMOO" ||
		providers[2].ID != "dmm" || providers[2].Name != "DMM" {
		t.Fatalf("unexpected map providers: %+v", providers)
	}
	wrapped, err := decodeProviders([]byte(`{"providers":[{"id":"p1","name":"P1"}]}`))
	if err != nil || len(wrapped) != 1 || wrapped[0].ID != "p1" {
		t.Fatalf("wrapped providers = %+v, %v", wrapped, err)
	}
	stringsList, err := decodeProviders([]byte(`["p1", "p2"]`))
	if err != nil || len(stringsList) != 2 || stringsList[1].Name != "p2" {
		t.Fatalf("string providers = %+v, %v", stringsList, err)
	}

	// Movie list as bare array.
	movies, err := decodeMovieList([]byte(`[{"id":"m1","title":"One"},{"provider":"avmoo","id":"m2"}]`))
	if err != nil || len(movies) != 2 || movies[0].Title != "One" || movies[1].Provider != "avmoo" {
		t.Fatalf("decodeMovieList = %+v, %v", movies, err)
	}
	// Empty wrapper object should produce no movies rather than a zero movie.
	none, err := decodeMovieList([]byte(`{"total":0}`))
	if err != nil || len(none) != 0 {
		t.Fatalf("decodeMovieList empty wrapper = %+v, %v", none, err)
	}

	actors, err := decodeActorList([]byte(`[{"id":"a1","name":"Alice"},{"name":"Bob"}]`))
	if err != nil || len(actors) != 2 || actors[0].Name != "Alice" || actors[1].Name != "Bob" {
		t.Fatalf("decodeActorList = %+v, %v", actors, err)
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`"plain"`, "plain"},
		{`{"translation":"译"}`, "译"},
		{`{"data":{"text":"嵌套"}}`, "嵌套"},
		{`{"translated_text":"x"}`, "x"},
		{`{"result":"y"}`, "y"},
		{`raw text`, "raw text"},
	} {
		got, err := decodeTranslatedText([]byte(tc.raw))
		if err != nil || got != tc.want {
			t.Fatalf("decodeTranslatedText(%s) = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestDecodeGroupedProviders(t *testing.T) {
	providers, err := decodeProviders([]byte(`{"data":{"movie_providers":{"JavBus":"https://bus","FANZA":"https://fanza"},"actor_providers":{"JavDB":"https://db","JavBus":"https://dup"}}}`))
	if err != nil {
		t.Fatalf("decodeProviders grouped: %v", err)
	}
	if len(providers) != 2 {
		t.Fatalf("expected 2 movie grouped providers, got %+v", providers)
	}
	if providers[0].ID != "FANZA" || providers[0].Name != "FANZA" || providers[0].Type != "movie" ||
		providers[1].ID != "JavBus" || providers[1].Type != "movie" {
		t.Fatalf("unexpected grouped providers: %+v", providers)
	}
	for _, provider := range providers {
		if provider.Type == "actor" || provider.ID == "JavDB" {
			t.Fatalf("actor provider must be excluded from movie filter options: %+v", providers)
		}
	}
	if providers[0].DisplayName() != "FANZA" {
		t.Fatalf("display name = %q", providers[0].DisplayName())
	}
	duplicated, err := decodeProviders([]byte(`[{"id":"dup","name":"First","type":"movie"},{"id":"dup","name":"Second","type":"movie"},{"id":"legacy","name":"Legacy"},{"id":"actor","name":"Actor","type":"actor"}]`))
	if err != nil {
		t.Fatalf("decodeProviders dedupe: %v", err)
	}
	if len(duplicated) != 2 || duplicated[0].ID != "dup" || duplicated[0].Name != "First" || duplicated[1].ID != "legacy" {
		t.Fatalf("unexpected deduplicated providers: %+v", duplicated)
	}
}

func TestTranslateGoogleFreeNoSecretsAndBadgeQuery(t *testing.T) {
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.URL.Path == "/v1/translate" {
			if r.Method != http.MethodGet {
				t.Errorf("google-free translate method = %s, want GET", r.Method)
			}
			q := r.URL.Query()
			if q.Get("q") != "hello" || q.Get("from") != "auto" || q.Get("to") != "zh" || q.Get("engine") != "googlefree" {
				t.Errorf("unexpected googlefree translate query: %s", r.URL.RawQuery)
			}
			for _, forbidden := range []string{
				"baidu-app-id", "baidu-app-key", "baidu-url",
				"google-api-key", "google-api-url",
				"deepl-api-key", "deepl-api-url",
				"openai-api-key", "openai-api-url", "openai-model",
				"key", "token", "secret",
			} {
				if q.Has(forbidden) {
					t.Errorf("google-free translate leaked parameter %s: %s", forbidden, r.URL.RawQuery)
				}
			}
			_, _ = w.Write([]byte(`{"text":"你好世界"}`))
			return
		}
		if r.URL.Path == "/v1/images/primary/avmoo/m1" {
			if r.URL.Query().Has("badge") {
				t.Errorf("badge must not be sent when empty: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := NewClient(server.URL, "tok", 5*time.Second)
	got, err := client.Translate(context.Background(), TranslateRequest{
		Text: "hello", Target: "zh", Engine: "google-free",
		BaiduKey: "baidu-secret-should-not-leak", GoogleAPIKey: "google-secret", OpenAIAPIKey: "openai-secret",
	})
	if err != nil || got != "你好世界" {
		t.Fatalf("google-free translate = %q, %v", got, err)
	}
	for _, forbidden := range []string{"baidu-secret", "google-secret", "openai-secret"} {
		if strings.Contains(gotQuery, forbidden) {
			t.Fatalf("google-free translate query leaked key %q: %s", forbidden, gotQuery)
		}
	}
	if _, err := client.DownloadImage(context.Background(), ImageRequest{Kind: "primary", Provider: "avmoo", ID: "m1"}); err != nil {
		t.Fatalf("DownloadImage without badge: %v", err)
	}
}
