package metatube

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultTimeout        = 30 * time.Second
	userAgent             = "emby-lite-metatube/1.0"
	maxJSONResponseBytes  = 32 << 20
	maxImageResponseBytes = 64 << 20
)

const (
	defaultBaiduTranslateURL  = "https://fanyi-api.baidu.com/api/trans/vip/translate"
	defaultGoogleTranslateURL = "https://translation.googleapis.com/language/translate/v2"
	defaultDeepLTranslateURL  = "https://api-free.deepl.com/v2/translate"
	defaultOpenAITranslateURL = "https://api.openai.com/v1/chat/completions"
)

// APIError describes a non-2xx response from metatube-server.
type APIError struct {
	StatusCode int
	Path       string
	Body       string
}

func (e *APIError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("metatube api %s: status %d: %s", e.Path, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("metatube api %s: status %d", e.Path, e.StatusCode)
}

// IsNotFound reports whether err is a 404 API error.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// Client is a thin HTTP client for metatube-server v1 APIs.
type Client struct {
	baseURL    string
	token      string
	timeout    time.Duration
	httpClient *http.Client
}

func NewClient(baseURL, token string, timeout time.Duration) *Client {
	return NewClientWithHTTPClient(baseURL, token, timeout, nil)
}

// NewClientFromConfig builds a client using the connection section of Config.
func NewClientFromConfig(cfg Config) *Client {
	cfg = cfg.Normalize()
	return NewClient(cfg.ServerURL, cfg.Token, time.Duration(cfg.Timeout)*time.Second)
}

// NewClientWithHTTPClient allows injecting a custom transport/proxy client.
func NewClientWithHTTPClient(baseURL, token string, timeout time.Duration, hc *http.Client) *Client {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	} else {
		clone := *hc
		if clone.Timeout == 0 {
			clone.Timeout = timeout
		}
		hc = &clone
	}
	hc.CheckRedirect = safeRedirectPolicy(hc.CheckRedirect)
	return &Client{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:      strings.TrimSpace(token),
		timeout:    timeout,
		httpClient: hc,
	}
}
func sensitiveRequestHeaders(req *http.Request) bool {
	if req == nil {
		return false
	}
	for _, key := range []string{"Authorization", "Proxy-Authorization", "X-Goog-Api-Key", "X-Api-Key", "Api-Key", "Cookie"} {
		if strings.TrimSpace(req.Header.Get(key)) != "" {
			return true
		}
	}
	if req.URL != nil {
		for key := range req.URL.Query() {
			lower := strings.ToLower(strings.TrimSpace(key))
			if strings.Contains(lower, "key") || strings.Contains(lower, "token") || strings.Contains(lower, "secret") {
				return true
			}
		}
	}
	return false
}

func safeRedirectPolicy(extra func(req *http.Request, via []*http.Request) error) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("metatube: stopped after 10 redirects")
		}
		for _, prior := range via {
			if sensitiveRequestHeaders(prior) {
				return errors.New("metatube: redirects are not allowed for requests carrying credentials")
			}
		}
		if len(via) > 0 {
			if req == nil || req.URL == nil || via[0] == nil || via[0].URL == nil || !sameOriginParsed(via[0].URL, req.URL) {
				return errors.New("metatube: cross-origin redirect rejected")
			}
		}
		if extra != nil {
			return extra(req, via)
		}
		return nil
	}
}

func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any, accept string, limit int64) ([]byte, http.Header, error) {
	if c == nil || c.baseURL == "" {
		return nil, nil, errors.New("metatube server url is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("metatube encode request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, nil, fmt.Errorf("metatube build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	hc := c.httpClient
	if hc == nil {
		hc = &http.Client{Timeout: c.timeout, CheckRedirect: safeRedirectPolicy(nil)}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("metatube request %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.Header, fmt.Errorf("metatube read response: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, resp.Header, fmt.Errorf("metatube response too large (limit %d bytes)", limit)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.Header, &APIError{
			StatusCode: resp.StatusCode,
			Path:       path,
			Body:       truncateString(strings.TrimSpace(string(data)), 512),
		}
	}
	return data, resp.Header, nil
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

// Provider describes a metatube-server provider.
type Provider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

func (p Provider) DisplayName() string {
	if strings.TrimSpace(p.Name) != "" {
		return p.Name
	}
	return p.ID
}

// Health checks server availability with GET /healthz.
func (c *Client) Health(ctx context.Context) error {
	_, _, err := c.request(ctx, http.MethodGet, "/healthz", nil, nil, "application/json", maxJSONResponseBytes)
	return err
}

// Ping is an alias of Health for connectivity checks.
func (c *Client) Ping(ctx context.Context) error {
	return c.Health(ctx)
}

// TestConnection is an alias of Health used by admin connection tests.
func (c *Client) TestConnection(ctx context.Context) error {
	return c.Health(ctx)
}

// ListProviders returns providers exposed by GET /v1/providers.
func (c *Client) ListProviders(ctx context.Context) ([]Provider, error) {
	data, _, err := c.request(ctx, http.MethodGet, "/v1/providers", nil, nil, "application/json", maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	return decodeProviders(data)
}

// StringList decodes either a JSON array of strings (or objects with
// name/title/value) or a single string.
type StringList []string

func (s *StringList) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*s = nil
		return nil
	}
	if data[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(data, &items); err != nil {
			return err
		}
		out := make(StringList, 0, len(items))
		for _, item := range items {
			str, ok, err := decodeFlexibleString(item)
			if err != nil {
				return err
			}
			if ok {
				out = append(out, str)
			}
		}
		*s = out
		return nil
	}
	str, ok, err := decodeFlexibleString(data)
	if err != nil {
		return err
	}
	if ok {
		*s = StringList{str}
	} else {
		*s = nil
	}
	return nil
}

func decodeFlexibleString(raw []byte) (string, bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", false, nil
	}
	switch raw[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", false, err
		}
		s = strings.TrimSpace(s)
		return s, s != "", nil
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", false, err
		}
		for _, key := range []string{"name", "title", "value", "text", "id"} {
			if v, ok := obj[key]; ok {
				if str, ok2, err := decodeFlexibleString(v); err != nil {
					return "", false, err
				} else if ok2 {
					return str, true, nil
				}
			}
		}
		return "", false, nil
	default:
		var num json.Number
		if err := json.Unmarshal(raw, &num); err == nil {
			str := strings.TrimSpace(num.String())
			return str, str != "", nil
		}
		return "", false, nil
	}
}

// ActorRef is an actor reference embedded in movie metadata.
type ActorRef struct {
	Name     string   `json:"name"`
	ID       string   `json:"id,omitempty"`
	Provider string   `json:"provider,omitempty"`
	Images   []string `json:"images,omitempty"`
}

func (a *ActorRef) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*a = ActorRef{}
		return nil
	}
	if data[0] == '"' {
		var name string
		if err := json.Unmarshal(data, &name); err != nil {
			return err
		}
		*a = ActorRef{Name: strings.TrimSpace(name)}
		return nil
	}
	var aux struct {
		Name     string     `json:"name"`
		Actor    string     `json:"actor"`
		Title    string     `json:"title"`
		ID       string     `json:"id"`
		Provider string     `json:"provider"`
		Images   StringList `json:"images"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	name := firstNonEmpty(aux.Name, aux.Actor, aux.Title)
	*a = ActorRef{
		Name:     strings.TrimSpace(name),
		ID:       strings.TrimSpace(aux.ID),
		Provider: strings.TrimSpace(aux.Provider),
		Images:   append([]string(nil), aux.Images...),
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Movie carries metatube-server movie search/detail metadata.
type Movie struct {
	Provider       string     `json:"provider,omitempty"`
	ID             string     `json:"id,omitempty"`
	Number         string     `json:"number,omitempty"`
	Title          string     `json:"title,omitempty"`
	TitleAlias     string     `json:"title_alias,omitempty"`
	Series         string     `json:"series,omitempty"`
	SeriesID       string     `json:"series_id,omitempty"`
	Maker          string     `json:"maker,omitempty"`
	Label          string     `json:"label,omitempty"`
	Director       string     `json:"director,omitempty"`
	Actors         []ActorRef `json:"actors,omitempty"`
	Genres         StringList `json:"genres,omitempty"`
	Summary        string     `json:"summary,omitempty"`
	Score          float64    `json:"score,omitempty"`
	Rating         float64    `json:"rating,omitempty"`
	Runtime        int        `json:"runtime,omitempty"`
	ReleaseDate    string     `json:"release_date,omitempty"`
	Cover          string     `json:"cover,omitempty"`
	BigCover       string     `json:"big_cover,omitempty"`
	Thumb          string     `json:"thumb,omitempty"`
	Poster         string     `json:"poster,omitempty"`
	Backdrop       string     `json:"backdrop,omitempty"`
	Images         StringList `json:"images,omitempty"`
	MetadataSource string     `json:"metadata_source,omitempty"`
	Raw            any        `json:"-"`
}

// MovieSearchOptions controls SearchMovies provider filtering.
type MovieSearchOptions struct {
	Provider string
	Fallback *bool
	Language string
}

// SearchMovies searches movies via GET /v1/movies/search.
func (c *Client) SearchMovies(ctx context.Context, query string, opts *MovieSearchOptions) ([]Movie, error) {
	q := url.Values{}
	q.Set("q", strings.TrimSpace(query))
	if opts != nil {
		if p := strings.TrimSpace(opts.Provider); p != "" {
			q.Set("provider", p)
		}
		if opts.Fallback != nil {
			q.Set("fallback", strconv.FormatBool(*opts.Fallback))
		}
		if lang := strings.TrimSpace(opts.Language); lang != "" {
			q.Set("lang", lang)
		}
	}
	data, _, err := c.request(ctx, http.MethodGet, "/v1/movies/search", q, nil, "application/json", maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	return decodeMovieList(data)
}

// GetMovie fetches movie details via GET /v1/movies/:provider/:id.
func (c *Client) GetMovie(ctx context.Context, provider, id string) (*Movie, error) {
	provider = strings.TrimSpace(provider)
	id = strings.TrimSpace(id)
	if provider == "" || id == "" {
		return nil, fmt.Errorf("metatube GetMovie: provider and id are required")
	}
	path := "/v1/movies/" + url.PathEscape(provider) + "/" + url.PathEscape(id)
	data, _, err := c.request(ctx, http.MethodGet, path, nil, nil, "application/json", maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	return decodeMovie(data)
}

// Actor carries actor metadata returned by actor endpoints.
type Actor struct {
	Provider            string     `json:"provider,omitempty"`
	ID                  string     `json:"id,omitempty"`
	Name                string     `json:"name,omitempty"`
	Aliases             StringList `json:"aliases,omitempty"`
	Images              []string   `json:"images,omitempty"`
	Summary             string     `json:"summary,omitempty"`
	Overview            string     `json:"overview,omitempty"`
	PremiereDate        string     `json:"premiere_date,omitempty"`
	BirthDate           string     `json:"birth_date,omitempty"`
	Birthday            string     `json:"birthday,omitempty"`
	DebutDate           string     `json:"debut_date,omitempty"`
	Nationality         string     `json:"nationality,omitempty"`
	ProductionLocations StringList `json:"production_locations,omitempty"`
}

// SearchActors searches actors via GET /v1/actors/search.
func (c *Client) SearchActors(ctx context.Context, query, provider string) ([]Actor, error) {
	q := url.Values{}
	q.Set("q", strings.TrimSpace(query))
	if p := strings.TrimSpace(provider); p != "" {
		q.Set("provider", p)
	}
	data, _, err := c.request(ctx, http.MethodGet, "/v1/actors/search", q, nil, "application/json", maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	return decodeActorList(data)
}

// GetActor fetches actor details via GET /v1/actors/:provider/:id.
func (c *Client) GetActor(ctx context.Context, provider, id string) (*Actor, error) {
	provider = strings.TrimSpace(provider)
	id = strings.TrimSpace(id)
	if provider == "" || id == "" {
		return nil, fmt.Errorf("metatube GetActor: provider and id are required")
	}
	path := "/v1/actors/" + url.PathEscape(provider) + "/" + url.PathEscape(id)
	data, _, err := c.request(ctx, http.MethodGet, path, nil, nil, "application/json", maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	return decodeActor(data)
}

// ImageRequest describes a GET /v1/images/{kind}/{provider}/{id} request.
type ImageRequest struct {
	Kind     string // primary | thumb | backdrop
	Provider string
	ID       string
	Ratio    *float64
	Pos      *int
	Auto     *bool
	Badge    string
	Quality  int
	URL      string
}

// DownloadImage downloads processed image bytes from metatube-server.
func (c *Client) DownloadImage(ctx context.Context, req ImageRequest) ([]byte, error) {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	switch kind {
	case "primary", "thumb", "backdrop":
	default:
		return nil, fmt.Errorf("metatube DownloadImage: invalid kind %q (expected primary, thumb or backdrop)", req.Kind)
	}
	provider := strings.TrimSpace(req.Provider)
	id := strings.TrimSpace(req.ID)
	if provider == "" || id == "" {
		return nil, fmt.Errorf("metatube DownloadImage: provider and id are required")
	}
	q := url.Values{}
	if req.Ratio != nil {
		q.Set("ratio", strconv.FormatFloat(*req.Ratio, 'f', -1, 64))
	}
	if req.Pos != nil {
		q.Set("pos", strconv.Itoa(*req.Pos))
	}
	if req.Auto != nil {
		q.Set("auto", strconv.FormatBool(*req.Auto))
	}
	if badge := strings.TrimSpace(req.Badge); badge != "" {
		q.Set("badge", badge)
	}
	if req.Quality > 0 {
		q.Set("quality", strconv.Itoa(req.Quality))
	}
	if rawURL := strings.TrimSpace(req.URL); rawURL != "" {
		q.Set("url", rawURL)
	}
	path := "/v1/images/" + kind + "/" + url.PathEscape(provider) + "/" + url.PathEscape(id)
	data, _, err := c.request(ctx, http.MethodGet, path, q, nil, "*/*", maxImageResponseBytes)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("metatube DownloadImage: empty image response")
	}
	return data, nil
}

// TranslateRequest is sent to GET /v1/translate.
type TranslateRequest struct {
	Text          string `json:"text"`
	Source        string `json:"source,omitempty"`
	Target        string `json:"target"`
	Engine        string `json:"engine,omitempty"`
	BaiduAppID    string `json:"baidu_app_id,omitempty"`
	BaiduKey      string `json:"baidu_key,omitempty"`
	BaiduURL      string `json:"baidu_url,omitempty"`
	GoogleAPIKey  string `json:"google_api_key,omitempty"`
	GoogleURL     string `json:"google_url,omitempty"`
	GoogleFreeURL string `json:"google_free_url,omitempty"`
	DeepLAPIKey   string `json:"deepl_api_key,omitempty"`
	DeepLURL      string `json:"deepl_url,omitempty"`
	OpenAIAPIKey  string `json:"openai_api_key,omitempty"`
	OpenAIURL     string `json:"openai_url,omitempty"`
	OpenAIModel   string `json:"openai_model,omitempty"`
}

// Translate translates text. Keyless google-free uses the upstream
// /v1/translate endpoint; every keyed engine posts directly to its official
// HTTPS API so API keys never appear in URL query strings.
func (c *Client) Translate(ctx context.Context, req TranslateRequest) (string, error) {
	if strings.TrimSpace(req.Text) == "" {
		return "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	engine := strings.ToLower(strings.TrimSpace(req.Engine))
	var (
		translated string
		err        error
	)
	switch engine {
	case TranslationEngineBaidu:
		translated, err = c.translateBaidu(ctx, req)
	case TranslationEngineGoogle:
		translated, err = c.translateGoogle(ctx, req)
	case TranslationEngineDeepL:
		translated, err = c.translateDeepL(ctx, req)
	case TranslationEngineOpenAI:
		translated, err = c.translateOpenAI(ctx, req)
	case "", TranslationEngineGoogleFree, "googlefree", "google_free":
		translated, err = c.translateGoogleFree(ctx, req)
	default:
		err = fmt.Errorf("unsupported translation engine %q", req.Engine)
	}
	if err != nil {
		return "", sanitizeTranslateError(err, req)
	}
	return translated, nil
}

func (c *Client) translateGoogleFree(ctx context.Context, req TranslateRequest) (string, error) {
	q := url.Values{}
	q.Set("q", req.Text)
	from := strings.TrimSpace(req.Source)
	if from == "" {
		from = "auto"
	}
	q.Set("from", from)
	q.Set("to", strings.TrimSpace(req.Target))
	q.Set("engine", "googlefree")
	data, _, err := c.request(ctx, http.MethodGet, "/v1/translate", q, nil, "application/json", maxJSONResponseBytes)
	if err != nil {
		return "", err
	}
	return decodeTranslatedText(data)
}

func (c *Client) keyedTranslationClient() *http.Client {
	var h *http.Client
	if c.httpClient == nil {
		h = &http.Client{Timeout: c.timeout}
	} else {
		clone := *c.httpClient
		h = &clone
	}
	if h.Timeout == 0 {
		h.Timeout = c.timeout
	}
	h.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return errors.New("translate: redirects are not allowed for credentialed requests")
	}
	return h
}

func (c *Client) postTranslation(ctx context.Context, endpoint, contentType string, body []byte, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("translate build request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := c.keyedTranslationClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("translate request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("translate read response: %w", err)
	}
	if int64(len(data)) > maxJSONResponseBytes {
		return nil, fmt.Errorf("translate response too large (limit %d bytes)", maxJSONResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("translate api status %d: %s", resp.StatusCode, truncateString(strings.TrimSpace(string(data)), 512))
	}
	return data, nil
}

func effectiveTranslateURL(custom, fallback string) string {
	if v := strings.TrimSpace(custom); v != "" {
		return v
	}
	return fallback
}

func openAIChatEndpoint(custom string) string {
	raw := strings.TrimSpace(custom)
	if raw == "" {
		return defaultOpenAITranslateURL
	}
	trimmed := strings.TrimRight(raw, "/")
	if strings.HasSuffix(strings.ToLower(trimmed), "/chat/completions") {
		return trimmed
	}
	return trimmed + "/chat/completions"
}

func baiduTranslationSalt() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 10)
}

func decodeRawScalar(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	return string(trimmed)
}

func (c *Client) translateBaidu(ctx context.Context, req TranslateRequest) (string, error) {
	key := strings.TrimSpace(req.BaiduKey)
	if key == "" {
		return "", errors.New("baidu translate: api key is not configured")
	}
	appID := strings.TrimSpace(req.BaiduAppID)
	if appID == "" {
		return "", errors.New("baidu translate: app id is not configured")
	}
	target := normalizeBaiduLanguage(req.Target)
	from := normalizeBaiduLanguage(req.Source)
	if from == "" {
		from = "auto"
	}
	salt := baiduTranslationSalt()
	sum := md5.Sum([]byte(appID + req.Text + salt + key))
	form := url.Values{}
	form.Set("q", req.Text)
	form.Set("from", from)
	form.Set("to", target)
	form.Set("appid", appID)
	form.Set("salt", salt)
	form.Set("sign", hex.EncodeToString(sum[:]))
	endpoint := effectiveTranslateURL(req.BaiduURL, defaultBaiduTranslateURL)
	data, err := c.postTranslation(ctx, endpoint, "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if err != nil {
		return "", err
	}
	var resp struct {
		ErrorCode   json.RawMessage `json:"error_code"`
		ErrorMsg    string          `json:"error_msg"`
		TransResult []struct {
			Dst string `json:"dst"`
		} `json:"trans_result"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("baidu translate decode response: %w", err)
	}
	if code := strings.TrimSpace(decodeRawScalar(resp.ErrorCode)); code != "" && code != "0" {
		return "", fmt.Errorf("baidu translate error %s: %s", code, strings.TrimSpace(resp.ErrorMsg))
	}
	if len(resp.TransResult) == 0 {
		return "", errors.New("baidu translate: empty translation result")
	}
	parts := make([]string, 0, len(resp.TransResult))
	for _, item := range resp.TransResult {
		parts = append(parts, item.Dst)
	}
	return strings.Join(parts, "\n"), nil
}

func (c *Client) translateGoogle(ctx context.Context, req TranslateRequest) (string, error) {
	key := strings.TrimSpace(req.GoogleAPIKey)
	if key == "" {
		return "", errors.New("google translate: api key is not configured")
	}
	payload := map[string]any{
		"q":      req.Text,
		"target": normalizeGoogleLanguage(req.Target),
		"format": "text",
	}
	if from := normalizeGoogleLanguage(req.Source); from != "" && !strings.EqualFold(from, "auto") {
		payload["source"] = from
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("google translate encode request: %w", err)
	}
	endpoint := effectiveTranslateURL(req.GoogleURL, defaultGoogleTranslateURL)
	data, err := c.postTranslation(ctx, endpoint, "application/json", body, map[string]string{
		"X-Goog-Api-Key": key,
	})
	if err != nil {
		return "", err
	}
	var resp struct {
		Data struct {
			Translations []struct {
				TranslatedText string `json:"translatedText"`
			} `json:"translations"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("google translate decode response: %w", err)
	}
	if resp.Error != nil && strings.TrimSpace(resp.Error.Message) != "" {
		return "", fmt.Errorf("google translate error: %s", strings.TrimSpace(resp.Error.Message))
	}
	if len(resp.Data.Translations) == 0 {
		return "", errors.New("google translate: empty translation result")
	}
	parts := make([]string, 0, len(resp.Data.Translations))
	for _, item := range resp.Data.Translations {
		parts = append(parts, item.TranslatedText)
	}
	return strings.Join(parts, "\n"), nil
}

func (c *Client) translateDeepL(ctx context.Context, req TranslateRequest) (string, error) {
	key := strings.TrimSpace(req.DeepLAPIKey)
	if key == "" {
		return "", errors.New("deepl translate: api key is not configured")
	}
	target := normalizeDeepLTarget(req.Target)
	payload := map[string]any{
		"text":        []string{req.Text},
		"target_lang": target,
	}
	if from := normalizeDeepLSource(req.Source); from != "" {
		payload["source_lang"] = from
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("deepl translate encode request: %w", err)
	}
	endpoint := effectiveTranslateURL(req.DeepLURL, defaultDeepLTranslateURL)
	data, err := c.postTranslation(ctx, endpoint, "application/json", body, map[string]string{
		"Authorization": "DeepL-Auth-Key " + key,
	})
	if err != nil {
		return "", err
	}
	var resp struct {
		Translations []struct {
			Text string `json:"text"`
		} `json:"translations"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("deepl translate decode response: %w", err)
	}
	if len(resp.Translations) == 0 {
		if msg := strings.TrimSpace(resp.Message); msg != "" {
			return "", fmt.Errorf("deepl translate error: %s", msg)
		}
		return "", errors.New("deepl translate: empty translation result")
	}
	parts := make([]string, 0, len(resp.Translations))
	for _, item := range resp.Translations {
		parts = append(parts, item.Text)
	}
	return strings.Join(parts, "\n"), nil
}

func (c *Client) translateOpenAI(ctx context.Context, req TranslateRequest) (string, error) {
	key := strings.TrimSpace(req.OpenAIAPIKey)
	if key == "" {
		return "", errors.New("openai translate: api key is not configured")
	}
	model := strings.TrimSpace(req.OpenAIModel)
	if model == "" {
		model = "gpt-4o-mini"
	}
	target := strings.TrimSpace(req.Target)
	system := "You are a translation engine. Render the user's text in " + target + ". Return only the translated text."
	if target == "" {
		system = "You are a translation engine. Translate the user's text. Return only the translated text."
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": req.Text},
		},
		"stream": false,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("openai translate encode request: %w", err)
	}
	endpoint := openAIChatEndpoint(req.OpenAIURL)
	data, err := c.postTranslation(ctx, endpoint, "application/json", body, map[string]string{
		"Authorization": "Bearer " + key,
	})
	if err != nil {
		return "", err
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("openai translate decode response: %w", err)
	}
	if resp.Error != nil && strings.TrimSpace(resp.Error.Message) != "" {
		return "", fmt.Errorf("openai translate error: %s", strings.TrimSpace(resp.Error.Message))
	}
	if len(resp.Choices) == 0 {
		return "", errors.New("openai translate: empty translation result")
	}
	translated := strings.TrimSpace(resp.Choices[0].Message.Content)
	if translated == "" {
		return "", errors.New("openai translate: empty translation result")
	}
	return translated, nil
}
func sanitizeTranslateError(err error, req TranslateRequest) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	secrets := []string{req.BaiduKey, req.GoogleAPIKey, req.DeepLAPIKey, req.OpenAIAPIKey}
	for _, secret := range secrets {
		secret = strings.TrimSpace(secret)
		if secret == "" {
			continue
		}
		for _, variant := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
			if variant != "" {
				msg = strings.ReplaceAll(msg, variant, "[REDACTED]")
			}
		}
	}
	return errors.New(msg)
}

func decodeTranslatedText(data []byte) (string, error) {
	raw := strings.TrimSpace(string(data))
	if raw == "" {
		return "", nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal([]byte(raw), &s); err == nil {
			return s, nil
		}
	}
	if raw[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &obj); err == nil {
			for _, key := range []string{"text", "translation", "translated_text", "result", "data"} {
				v, ok := obj[key]
				if !ok {
					continue
				}
				trimmed := bytes.TrimSpace(v)
				if len(trimmed) == 0 {
					continue
				}
				if trimmed[0] == '{' {
					if nested, err := decodeTranslatedText(trimmed); err == nil && nested != "" {
						return nested, nil
					}
					continue
				}
				if str, ok2, err := decodeFlexibleString(trimmed); err == nil && ok2 {
					return str, nil
				}
			}
			return raw, nil
		}
	}
	return raw, nil
}

// ---- decoding helpers ----

func decodeProviders(raw []byte) ([]Provider, error) {
	items, err := decodeProvidersRaw(raw)
	if err != nil {
		return nil, err
	}
	return movieProvidersOnly(items), nil
}

// movieProvidersOnly keeps only movie and legacy untyped providers, excludes
// actor entries, and deduplicates by provider ID for the movie filter UI.
func movieProvidersOnly(items []Provider) []Provider {
	out := make([]Provider, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, p := range items {
		p.ID = strings.TrimSpace(p.ID)
		p.Name = strings.TrimSpace(p.Name)
		p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		if p.ID == "" {
			p.ID = p.Name
		}
		if p.ID == "" {
			continue
		}
		if p.Name == "" {
			p.Name = p.ID
		}
		if p.Type != "" && p.Type != "movie" {
			continue
		}
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	return out
}

func decodeProvidersRaw(raw []byte) ([]Provider, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		out := make([]Provider, 0, len(items))
		for _, item := range items {
			p, ok, err := decodeProviderValue(item, "")
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, p)
			}
		}
		return out, nil
	}
	if raw[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		if items, matched, err := decodeGroupedProviders(obj); matched || err != nil {
			return items, err
		}
		for _, key := range []string{"providers", "data", "items", "list", "results"} {
			if v, ok := obj[key]; ok {
				trimmed := bytes.TrimSpace(v)
				if len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{') {
					items, err := decodeProviders(v)
					if err == nil && items != nil {
						return items, nil
					}
				}
			}
		}
		keys := make([]string, 0, len(obj))
		for key := range obj {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := make([]Provider, 0, len(keys))
		for _, key := range keys {
			p, ok, err := decodeProviderValue(obj[key], key)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, p)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("metatube: unexpected providers payload")
}

func decodeGroupedProviders(obj map[string]json.RawMessage) ([]Provider, bool, error) {
	movieRaw, hasMovie := obj["movie_providers"]
	actorRaw, hasActor := obj["actor_providers"]
	if !hasMovie && !hasActor {
		return nil, false, nil
	}
	out := make([]Provider, 0)
	appendGroup := func(raw json.RawMessage, providerType string) error {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			return nil
		}
		if raw[0] != '{' {
			return fmt.Errorf("metatube: unexpected %s payload", providerType)
		}
		var grouped map[string]json.RawMessage
		if err := json.Unmarshal(raw, &grouped); err != nil {
			return err
		}
		names := make([]string, 0, len(grouped))
		for name := range grouped {
			name = strings.TrimSpace(name)
			if name != "" {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		seen := make(map[string]bool, len(names))
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, Provider{ID: name, Name: name, Type: providerType})
		}
		return nil
	}
	if hasMovie {
		if err := appendGroup(movieRaw, "movie"); err != nil {
			return nil, true, err
		}
	}
	if hasActor {
		if err := appendGroup(actorRaw, "actor"); err != nil {
			return nil, true, err
		}
	}
	return out, true, nil
}

func decodeProviderValue(raw []byte, fallbackID string) (Provider, bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		if fallbackID == "" {
			return Provider{}, false, nil
		}
		return Provider{ID: fallbackID, Name: fallbackID}, true, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return Provider{}, false, err
		}
		s = strings.TrimSpace(s)
		if fallbackID != "" {
			name := s
			if name == "" {
				name = fallbackID
			}
			return Provider{ID: fallbackID, Name: name}, true, nil
		}
		if s == "" {
			return Provider{}, false, nil
		}
		return Provider{ID: s, Name: s}, true, nil
	}
	if raw[0] == '{' {
		var wire struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Provider    string `json:"provider"`
			DisplayName string `json:"display_name"`
			Type        string `json:"type"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			return Provider{}, false, err
		}
		id := firstNonEmpty(wire.ID, wire.Provider, fallbackID)
		name := firstNonEmpty(wire.Name, wire.DisplayName, id, fallbackID)
		if id == "" && name == "" {
			return Provider{}, false, nil
		}
		if id == "" {
			id = name
		}
		return Provider{ID: id, Name: name, Type: strings.TrimSpace(wire.Type)}, true, nil
	}
	return Provider{}, false, nil
}

func decodeMovie(raw []byte) (*Movie, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, fmt.Errorf("metatube: empty movie response")
	}
	var m Movie
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m.ID == "" && m.Title == "" && m.Number == "" && m.Provider == "" {
		var wrap struct {
			Movie  *Movie `json:"movie"`
			Data   *Movie `json:"data"`
			Item   *Movie `json:"item"`
			Result *Movie `json:"result"`
		}
		if err := json.Unmarshal(raw, &wrap); err == nil {
			switch {
			case wrap.Movie != nil:
				return wrap.Movie, nil
			case wrap.Data != nil:
				return wrap.Data, nil
			case wrap.Item != nil:
				return wrap.Item, nil
			case wrap.Result != nil:
				return wrap.Result, nil
			}
		}
	}
	return &m, nil
}

func decodeMovieList(raw []byte) ([]Movie, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		out := make([]Movie, 0, len(items))
		for _, item := range items {
			m, err := decodeMovie(item)
			if err != nil {
				return nil, err
			}
			if m != nil {
				out = append(out, *m)
			}
		}
		return out, nil
	}
	if raw[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		for _, key := range []string{"movies", "data", "items", "results", "list"} {
			if v, ok := obj[key]; ok {
				trimmed := bytes.TrimSpace(v)
				if len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{') {
					items, err := decodeMovieList(v)
					if err == nil {
						return items, nil
					}
				}
			}
		}
		m, err := decodeMovie(raw)
		if err != nil {
			return nil, err
		}
		if m == nil || (m.ID == "" && m.Title == "" && m.Number == "" && m.Provider == "") {
			return nil, nil
		}
		return []Movie{*m}, nil
	}
	return nil, fmt.Errorf("metatube: unexpected movies payload")
}

func decodeActor(raw []byte) (*Actor, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, fmt.Errorf("metatube: empty actor response")
	}
	var a Actor
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.ID == "" && a.Name == "" && a.Provider == "" {
		var wrap struct {
			Actor  *Actor `json:"actor"`
			Data   *Actor `json:"data"`
			Item   *Actor `json:"item"`
			Result *Actor `json:"result"`
		}
		if err := json.Unmarshal(raw, &wrap); err == nil {
			switch {
			case wrap.Actor != nil:
				return wrap.Actor, nil
			case wrap.Data != nil:
				return wrap.Data, nil
			case wrap.Item != nil:
				return wrap.Item, nil
			case wrap.Result != nil:
				return wrap.Result, nil
			}
		}
	}
	return &a, nil
}

func decodeActorList(raw []byte) ([]Actor, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		out := make([]Actor, 0, len(items))
		for _, item := range items {
			a, err := decodeActor(item)
			if err != nil {
				return nil, err
			}
			if a != nil {
				out = append(out, *a)
			}
		}
		return out, nil
	}
	if raw[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		for _, key := range []string{"actors", "data", "items", "results", "list"} {
			if v, ok := obj[key]; ok {
				trimmed := bytes.TrimSpace(v)
				if len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{') {
					items, err := decodeActorList(v)
					if err == nil {
						return items, nil
					}
				}
			}
		}
		a, err := decodeActor(raw)
		if err != nil {
			return nil, err
		}
		if a == nil || (a.ID == "" && a.Name == "" && a.Provider == "") {
			return nil, nil
		}
		return []Actor{*a}, nil
	}
	return nil, fmt.Errorf("metatube: unexpected actors payload")
}
