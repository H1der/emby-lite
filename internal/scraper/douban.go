package scraper

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"emby-lite/internal/model"

	"gorm.io/gorm/clause"
)

const (
	doubanCacheProvider = "douban"
	doubanCacheTTL      = 7 * 24 * time.Hour
	doubanFrodoAPIKey   = "0dad551ec0f84ed02907ff5c42e8ec70"
	doubanFrodoSecret   = "bf7dddc7c9cfe6f7"
	doubanImdbAPIKey    = "0ab215a8b1977939201640fa14c66bab"
	doubanFrodoUA       = "api-client/1 com.douban.frodo/7.22.0.beta9(231) Android/23 product/Mate 40 vendor/HUAWEI model/Mate 40 brand/HUAWEI rom/android network/wifi platform/AndroidPad"
)

var (
	mixedZhEnRoleRe = regexp.MustCompile(`^(.+?[\p{Han}][^A-Za-z]*?)\s+[A-Za-z0-9].*$`)
	doubanIDRe      = regexp.MustCompile(`(?:\b|/)(\d{5,})(?:\b|/)`)
)

type doubanCelebrity struct {
	Name      string `json:"name"`
	LatinName string `json:"latin_name"`
	Character string `json:"character"`
}

// EnhanceItemDoubanRoles enriches non-Chinese Actor/GuestStar role names on an Item using Douban
// celebrities API (cached in provider_cache, routed through netproxy, silent degradation on errors).
func (s *Service) EnhanceItemDoubanRoles(ctx context.Context, item *model.Item) (int, error) {
	if s.db == nil || item == nil || (item.Type != "Movie" && item.Type != "Series") {
		return 0, nil
	}
	if !s.shouldUseDoubanRole(item.LibraryID) {
		return 0, nil
	}

	type personJoin struct {
		ItemID   string
		PersonID string
		Name     string
		RoleType string
		RoleName string
	}
	var rows []personJoin
	_ = s.db.Read().Table("item_people").
		Select("item_people.item_id, item_people.person_id, people.name, item_people.role_type, item_people.role_name").
		Joins("JOIN people ON people.id = item_people.person_id").
		Where("item_people.item_id = ? AND item_people.role_type IN ?", item.ID, []string{"Actor", "GuestStar"}).
		Find(&rows).Error
	if len(rows) == 0 {
		return 0, nil
	}

	needAny := false
	for _, r := range rows {
		if !ContainsChinese(r.RoleName) {
			needAny = true
			break
		}
	}
	if !needAny {
		return 0, nil
	}

	subjectType := "movie"
	if item.Type == "Series" {
		subjectType = "tv"
	}
	subjectID := s.resolveDoubanSubjectID(ctx, item, subjectType)
	if subjectID == "" {
		return 0, nil
	}

	// Persist Douban external ID onto item if not already present.
	pids := decodeProviderIDsMap(item.ProviderIDsJSON)
	if strings.TrimSpace(pids["Douban"]) == "" {
		pids["Douban"] = subjectID
		if b, err := json.Marshal(pids); err == nil {
			item.ProviderIDsJSON = string(b)
			if ctx.Err() == nil {
				_ = s.db.Gorm.WithContext(ctx).Model(&model.Item{}).Where("id = ?", item.ID).Update("provider_ids_json", item.ProviderIDsJSON).Error
			}
		}
	}

	celebs := s.fetchDoubanCelebrities(ctx, subjectType, subjectID)
	if len(celebs) == 0 {
		return 0, nil
	}

	updated := 0
	for _, r := range rows {
		if ContainsChinese(r.RoleName) {
			continue
		}
		matched := matchDoubanCelebrity(celebs, r.Name)
		if matched == nil {
			continue
		}
		zhRole := CleanDoubanCharacter(matched.Character)
		if !ContainsChinese(zhRole) || zhRole == r.RoleName {
			continue
		}
		if err := s.db.Gorm.WithContext(ctx).Model(&model.ItemPerson{}).
			Where("item_id = ? AND person_id = ? AND role_type = ?", r.ItemID, r.PersonID, r.RoleType).
			Update("role_name", zhRole).Error; err == nil {
			updated++
		}
	}
	return updated, nil
}

type doubanRoleTarget struct {
	PersonID string
	Name     string
	RoleType string
	RoleName string
}

type doubanRoleUpdate struct {
	PersonID string
	RoleType string
	RoleName string
}

func (s *Service) loadDoubanRoleTargets(ctx context.Context, itemID string) []doubanRoleTarget {
	if s.db == nil || ctx.Err() != nil {
		return nil
	}
	type personJoin struct {
		PersonID string
		Name     string
		RoleType string
		RoleName string
	}
	var rows []personJoin
	if err := s.db.Read().WithContext(ctx).Table("item_people").
		Select("item_people.person_id, people.name, item_people.role_type, item_people.role_name").
		Joins("JOIN people ON people.id = item_people.person_id").
		Where("item_people.item_id = ? AND item_people.role_type IN ?", itemID, []string{"Actor", "GuestStar"}).
		Find(&rows).Error; err != nil {
		return nil
	}
	out := make([]doubanRoleTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, doubanRoleTarget{PersonID: r.PersonID, Name: r.Name, RoleType: r.RoleType, RoleName: r.RoleName})
	}
	return out
}

// prepareDoubanRoleUpdates performs the external Douban HTTP lookups (and cache
// reads/writes) outside any item/association transaction, returning the role
// updates to apply atomically by the caller.
func (s *Service) prepareDoubanRoleUpdates(ctx context.Context, item *model.Item, targets []doubanRoleTarget) []doubanRoleUpdate {
	if s.db == nil || item == nil || (item.Type != "Movie" && item.Type != "Series") {
		return nil
	}
	if !s.shouldUseDoubanRole(item.LibraryID) {
		return nil
	}
	needAny := false
	for _, r := range targets {
		if (r.RoleType == "Actor" || r.RoleType == "GuestStar") && !ContainsChinese(r.RoleName) {
			needAny = true
			break
		}
	}
	if !needAny {
		return nil
	}
	subjectType := "movie"
	if item.Type == "Series" {
		subjectType = "tv"
	}
	subjectID := s.resolveDoubanSubjectID(ctx, item, subjectType)
	if subjectID == "" {
		return nil
	}
	pids := decodeProviderIDsMap(item.ProviderIDsJSON)
	if strings.TrimSpace(pids["Douban"]) == "" {
		pids["Douban"] = subjectID
		if b, err := json.Marshal(pids); err == nil {
			item.ProviderIDsJSON = string(b)
		}
	}
	celebs := s.fetchDoubanCelebrities(ctx, subjectType, subjectID)
	if len(celebs) == 0 {
		return nil
	}
	var updates []doubanRoleUpdate
	for _, r := range targets {
		if r.RoleType != "Actor" && r.RoleType != "GuestStar" {
			continue
		}
		if ContainsChinese(r.RoleName) {
			continue
		}
		matched := matchDoubanCelebrity(celebs, r.Name)
		if matched == nil {
			continue
		}
		zhRole := CleanDoubanCharacter(matched.Character)
		if !ContainsChinese(zhRole) || zhRole == r.RoleName {
			continue
		}
		updates = append(updates, doubanRoleUpdate{PersonID: r.PersonID, RoleType: r.RoleType, RoleName: zhRole})
	}
	return updates
}

func (s *Service) shouldUseDoubanRole(libraryID string) bool {
	if !s.EnhanceEnabled() {
		return false
	}
	if s.EffectiveEnhanceConfig().EnableDoubanRole {
		return true
	}
	if s.db != nil && strings.TrimSpace(libraryID) != "" {
		var lib model.Library
		if err := s.db.Read().Select("metadata_options_json").Where("id = ?", libraryID).First(&lib).Error; err == nil {
			if lib.EffectiveMetadataOptions().EnableDoubanRole {
				return true
			}
		}
	}
	return false
}

func (s *Service) doubanHTTPClient() *http.Client {
	if s.netProxy != nil {
		return s.netProxy.NewHTTPClient(8 * time.Second)
	}
	return &http.Client{Timeout: 8 * time.Second}
}

func (s *Service) doubanBaseFrodo() string {
	if s.doubanBaseOverride != "" {
		return strings.TrimRight(s.doubanBaseOverride, "/")
	}
	return "https://frodo.douban.com"
}

func (s *Service) doubanBaseAPI() string {
	if s.doubanBaseOverride != "" {
		return strings.TrimRight(s.doubanBaseOverride, "/")
	}
	return "https://api.douban.com"
}

func (s *Service) resolveDoubanSubjectID(ctx context.Context, item *model.Item, subjectType string) string {
	pids := parseProviderIDsMap(item.ProviderIDsJSON)
	if id := extractDigitsID(pids["douban"]); id != "" {
		return id
	}

	// 1. Try IMDb -> Douban mapping
	if imdbID := pids["imdb"]; imdbID != "" {
		cacheKey := "imdb:" + strings.ToLower(imdbID)
		var cachedID string
		if s.getDoubanCache(ctx, cacheKey, &cachedID) {
			if cachedID != "" {
				return cachedID
			}
		} else {
			id := s.lookupDoubanByIMDb(ctx, imdbID)
			s.setDoubanCache(ctx, cacheKey, id)
			if id != "" {
				return id
			}
		}
	}

	// 2. Fallback to Frodo title search
	query := strings.TrimSpace(item.Name)
	if query == "" {
		return ""
	}
	cacheKey := fmt.Sprintf("search:%s:%s:%d", subjectType, strings.ToLower(query), item.Year)
	var cachedID string
	if s.getDoubanCache(ctx, cacheKey, &cachedID) {
		return cachedID
	}
	id := s.searchDoubanSubject(ctx, query, item.Year, subjectType)
	s.setDoubanCache(ctx, cacheKey, id)
	return id
}

func (s *Service) lookupDoubanByIMDb(ctx context.Context, imdbID string) string {
	endpoint := s.doubanBaseAPI() + "/v2/movie/imdb/" + url.PathEscape(imdbID)
	form := url.Values{"apikey": {doubanImdbAPIKey}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Emby-Lite/Douban")

	resp, err := s.doubanHTTPClient().Do(req)
	if err != nil {
		slog.Debug("douban imdb lookup failed", "imdb", imdbID, "err", err)
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var parsed struct {
		ID  string `json:"id"`
		Alt string `json:"alt"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	if id := extractDigitsID(parsed.ID); id != "" {
		return id
	}
	return extractDigitsID(parsed.Alt)
}

func (s *Service) searchDoubanSubject(ctx context.Context, query string, year int, subjectType string) string {
	ts := time.Now().UTC().Format("20060102")
	pathPart := "/api/v2/search/weixin"
	sig := buildDoubanSignature(pathPart, ts, "GET")
	endpoint := fmt.Sprintf("%s%s?q=%s&start=0&count=10&apiKey=%s&os_rom=android&_ts=%s&_sig=%s",
		s.doubanBaseFrodo(), pathPart, url.QueryEscape(query), doubanFrodoAPIKey, url.QueryEscape(ts), url.QueryEscape(sig))

	body := s.getDoubanFrodo(ctx, endpoint)
	if len(body) == 0 {
		return ""
	}
	var parsed struct {
		Items []struct {
			TargetType string `json:"target_type"`
			Target     struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Year  string `json:"year"`
			} `json:"target"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	for _, it := range parsed.Items {
		if it.Target.ID == "" {
			continue
		}
		if subjectType == "tv" && it.TargetType != "" && it.TargetType != "tv" && it.TargetType != "movie" {
			continue
		}
		if year > 0 && it.Target.Year != "" && it.Target.Year != fmt.Sprintf("%d", year) {
			continue
		}
		return extractDigitsID(it.Target.ID)
	}
	for _, it := range parsed.Items {
		if id := extractDigitsID(it.Target.ID); id != "" {
			return id
		}
	}
	return ""
}

func (s *Service) fetchDoubanCelebrities(ctx context.Context, subjectType, subjectID string) []doubanCelebrity {
	cacheKey := fmt.Sprintf("celebs:%s:%s", subjectType, subjectID)
	var cached []doubanCelebrity
	if s.getDoubanCache(ctx, cacheKey, &cached) {
		return cached
	}

	ts := time.Now().UTC().Format("20060102")
	pathPart := fmt.Sprintf("/api/v2/%s/%s/celebrities", subjectType, url.PathEscape(subjectID))
	sig := buildDoubanSignature(pathPart, ts, "GET")
	endpoint := fmt.Sprintf("%s%s?apiKey=%s&os_rom=android&_ts=%s&_sig=%s",
		s.doubanBaseFrodo(), pathPart, doubanFrodoAPIKey, url.QueryEscape(ts), url.QueryEscape(sig))

	body := s.getDoubanFrodo(ctx, endpoint)
	if len(body) == 0 {
		return nil
	}
	var parsed struct {
		Actors []doubanCelebrity `json:"actors"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return nil
	}
	s.setDoubanCache(ctx, cacheKey, parsed.Actors)
	return parsed.Actors
}

func (s *Service) getDoubanFrodo(ctx context.Context, endpoint string) []byte {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", doubanFrodoUA)
	resp, err := s.doubanHTTPClient().Do(req)
	if err != nil {
		slog.Debug("douban frodo request failed", "err", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	return body
}

func (s *Service) getDoubanCache(ctx context.Context, key string, dst any) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	if s.db == nil {
		return false
	}
	var row model.ProviderCache
	err := s.db.Read().WithContext(ctx).Where("provider = ? AND cache_key = ? AND expires_at > ?", doubanCacheProvider, key, time.Now().UTC()).First(&row).Error
	if err != nil || strings.TrimSpace(row.PayloadJSON) == "" {
		return false
	}
	return json.Unmarshal([]byte(row.PayloadJSON), dst) == nil
}

func (s *Service) setDoubanCache(ctx context.Context, key string, val any) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	if s.db == nil {
		return
	}
	b, err := json.Marshal(val)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	_ = s.db.Gorm.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&model.ProviderCache{
		Provider:    doubanCacheProvider,
		CacheKey:    key,
		PayloadJSON: string(b),
		ExpiresAt:   now.Add(doubanCacheTTL),
		UpdatedAt:   now,
	}).Error
}

func buildDoubanSignature(pathPart, ts, method string) string {
	raw := strings.Join([]string{strings.ToUpper(method), url.QueryEscape(pathPart), ts}, "&")
	mac := hmac.New(sha1.New, []byte(doubanFrodoSecret))
	_, _ = mac.Write([]byte(raw))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func extractDigitsID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if m := doubanIDRe.FindStringSubmatch(raw); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func matchDoubanCelebrity(celebs []doubanCelebrity, actorName string) *doubanCelebrity {
	target := normalizeActorKey(actorName)
	if target == "" {
		return nil
	}
	for i := range celebs {
		c := &celebs[i]
		if normalizeActorKey(c.Name) == target || normalizeActorKey(c.LatinName) == target {
			return c
		}
	}
	return nil
}

func normalizeActorKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "·", "")
	s = strings.ReplaceAll(s, "・", "")
	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

// CleanDoubanCharacter normalizes Douban character strings like "饰 钢铁侠 Tony Stark" -> "钢铁侠".
func CleanDoubanCharacter(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "饰 ")
	s = strings.TrimPrefix(s, "饰")
	s = strings.TrimPrefix(s, "配音 ")
	s = strings.TrimPrefix(s, "配 ")
	s = strings.TrimSpace(s)
	if idx := strings.IndexAny(s, "(/（"); idx > 0 {
		prefix := strings.TrimSpace(s[:idx])
		if ContainsChinese(prefix) {
			s = prefix
		}
	}
	if m := mixedZhEnRoleRe.FindStringSubmatch(s); len(m) >= 2 && ContainsChinese(m[1]) {
		s = strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(s)
}
