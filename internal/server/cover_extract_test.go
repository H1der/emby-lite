package server_test

import (
	"encoding/json"
	stdimg "image"
	"image/color"
	"image/jpeg"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

func TestExtractedCoverServingAspectRatioAndCollage(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler

	recSetup := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Cover Test",
	})
	if recSetup.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", recSetup.Code, recSetup.Body.String())
	}

	recAuth := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if recAuth.Code != http.StatusOK {
		t.Fatalf("auth failed: %d %s", recAuth.Code, recAuth.Body.String())
	}
	var authResp struct {
		AccessToken string `json:"AccessToken"`
		User        struct {
			ID string `json:"Id"`
		} `json:"User"`
	}
	if err := json.Unmarshal(recAuth.Body.Bytes(), &authResp); err != nil {
		t.Fatalf("decode auth: %v", err)
	}
	token := authResp.AccessToken
	userID := authResp.User.ID

	now := time.Now().UTC()
	lib := model.Library{
		ID:            "lib-home-vid",
		Name:          "家庭录像",
		Kind:          "movies",
		PathsJSON:     `["/media/home"]`,
		ShowInMyMedia: true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	srv.DB.Gorm.Create(&lib)

	mov := model.Item{
		ID:        "mov-extracted-1",
		LibraryID: lib.ID,
		Type:      "Movie",
		Name:      "海边日落",
		AddedAt:   now,
		UpdatedAt: now,
	}
	srv.DB.Gorm.Create(&mov)

	// Write a real 16:9 JPEG into <dataDir>/covers as an extracted cover.
	coverPath := filepath.Join(srv.Cfg.Storage.DataDir, "covers", "mo", mov.ID+"_primary.jpg")
	if err := os.MkdirAll(filepath.Dir(coverPath), 0o755); err != nil {
		t.Fatalf("mkdir cover dir: %v", err)
	}
	im := stdimg.NewRGBA(stdimg.Rect(0, 0, 640, 360))
	im.SetRGBA(10, 10, color.RGBA{R: 255, G: 120, B: 40, A: 255})
	f, err := os.Create(coverPath)
	if err != nil {
		t.Fatalf("create cover: %v", err)
	}
	if err := jpeg.Encode(f, im, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	_ = f.Close()

	srv.DB.Gorm.Create(&model.ItemImage{
		ID:         scanner.StableID("img", mov.ID+"|Primary|0"),
		ItemID:     mov.ID,
		Kind:       "Primary",
		IndexNum:   0,
		SourceType: "extracted",
		SourceRef:  coverPath,
		Tag:        "exttag001",
		Width:      640,
		Height:     360,
		UpdatedAt:  now,
	})
	srv.DB.BumpLibraryRevision()

	// 1. Item DTO exposes ImageTags.Primary and real 16:9 PrimaryImageAspectRatio.
	req := httptest.NewRequest(http.MethodGet, "/emby/Users/"+userID+"/Items?ParentId="+lib.ID, nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list items status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []struct {
			ID                      string            `json:"Id"`
			ImageTags               map[string]string `json:"ImageTags"`
			PrimaryImageAspectRatio float64           `json:"PrimaryImageAspectRatio"`
		} `json:"Items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list resp: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].ImageTags["Primary"] == "" {
		t.Fatalf("expected Primary tag for extracted cover, got %+v", listResp.Items)
	}
	if math.Abs(listResp.Items[0].PrimaryImageAspectRatio-(16.0/9.0)) > 0.01 {
		t.Fatalf("expected 16:9 PrimaryImageAspectRatio, got %v", listResp.Items[0].PrimaryImageAspectRatio)
	}

	// 2. Emby image endpoint serves the extracted cover with resizing.
	imgReq := httptest.NewRequest(http.MethodGet, "/emby/Items/"+mov.ID+"/Images/Primary?maxWidth=320&tag="+listResp.Items[0].ImageTags["Primary"], nil)
	imgRec := httptest.NewRecorder()
	h.ServeHTTP(imgRec, imgReq)
	if imgRec.Code != http.StatusOK {
		t.Fatalf("expected 200 serving extracted cover, got %d", imgRec.Code)
	}
	cfgImg, _, err := stdimg.DecodeConfig(imgRec.Body)
	if err != nil || cfgImg.Width != 320 || cfgImg.Height != 180 {
		t.Fatalf("expected resized 320x180 image, got %dx%d err=%v", cfgImg.Width, cfgImg.Height, err)
	}

	// 3. Library collage cover picks up extracted covers too.
	colReq := httptest.NewRequest(http.MethodPost, "/api/admin/libraries/"+lib.ID+"/cover/generate", nil)
	colReq.Header.Set("X-Emby-Token", token)
	colRec := httptest.NewRecorder()
	h.ServeHTTP(colRec, colReq)
	if colRec.Code != http.StatusOK {
		t.Fatalf("collage generate status=%d body=%s", colRec.Code, colRec.Body.String())
	}
	var colResp struct {
		PosterCount int `json:"poster_count"`
	}
	_ = json.Unmarshal(colRec.Body.Bytes(), &colResp)
	if colResp.PosterCount != 1 {
		t.Fatalf("expected library collage to use 1 extracted poster, got %d", colResp.PosterCount)
	}

	// 4. Dashboard exposes ffmpeg_available field.
	dashReq := httptest.NewRequest(http.MethodGet, "/api/admin/dashboard", nil)
	dashReq.Header.Set("X-Emby-Token", token)
	dashRec := httptest.NewRecorder()
	h.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("dashboard status=%d", dashRec.Code)
	}
	var dash map[string]any
	_ = json.Unmarshal(dashRec.Body.Bytes(), &dash)
	if _, ok := dash["ffmpeg_available"]; !ok {
		t.Fatalf("expected ffmpeg_available in dashboard response: %+v", dash)
	}
}

func TestLibraryMetadataOptionsCRUDAndEnforcement(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	recSetup := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Fetcher Opts Test",
	})
	if recSetup.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", recSetup.Code, recSetup.Body.String())
	}
	recAuth := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	var authResp struct {
		AccessToken string `json:"AccessToken"`
	}
	_ = json.Unmarshal(recAuth.Body.Bytes(), &authResp)
	token := authResp.AccessToken

	mediaDir := filepath.Join(tmp, "media-home")
	_ = os.MkdirAll(mediaDir, 0o755)
	_ = os.WriteFile(filepath.Join(mediaDir, "Clip.2025.mp4"), []byte("fake"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "Clip.2025.nfo"), []byte("<movie><title>NFO Custom Title</title></movie>"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "poster.jpg"), []byte("fakejpg"), 0o644)

	// 1. Create library with default metadata_options: embedded & screen_grabber must be OFF by default.
	recCreate := doJSON(t, h, http.MethodPost, "/api/admin/libraries", token, map[string]any{
		"name":  "默认电影库",
		"kind":  "movies",
		"paths": []string{mediaDir},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created struct {
		ID              string                       `json:"id"`
		MetadataOptions model.LibraryMetadataOptions `json:"metadata_options"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create resp: %v", err)
	}
	if created.MetadataOptions.HasDynamicCoverFetcher() {
		t.Fatalf("expected embedded & screen_grabber disabled by default, got %+v", created.MetadataOptions)
	}
	if !created.MetadataOptions.HasMetadataFetcher(model.FetcherLocalNFO) || !created.MetadataOptions.HasImageFetcher(model.FetcherLocalImages) {
		t.Fatalf("expected local_nfo and local_images enabled by default, got %+v", created.MetadataOptions)
	}

	// 2. Update library: disable local_nfo, local_images, and tmdb; enable screen_grabber before embedded.
	recUpdate := doJSON(t, h, http.MethodPut, "/api/admin/libraries/"+created.ID, token, map[string]any{
		"name":  "自制录像库",
		"kind":  "movies",
		"paths": []string{mediaDir},
		"metadata_options": map[string]any{
			"metadata_fetchers":      []string{},
			"metadata_fetcher_order": []string{"tmdb", "local_nfo"},
			"image_fetchers":         []string{"screen_grabber", "embedded"},
			"image_fetcher_order":    []string{"screen_grabber", "embedded", "local_images", "tmdb"},
			"auto_scrape_on_scan":    false,
		},
	})
	if recUpdate.Code != http.StatusOK {
		t.Fatalf("update library failed: %d %s", recUpdate.Code, recUpdate.Body.String())
	}
	var updated struct {
		MetadataOptions model.LibraryMetadataOptions `json:"metadata_options"`
	}
	_ = json.Unmarshal(recUpdate.Body.Bytes(), &updated)
	dyn := updated.MetadataOptions.OrderedDynamicImageFetchers()
	if len(dyn) != 2 || dyn[0] != model.FetcherScreenGrabber || dyn[1] != model.FetcherEmbedded {
		t.Fatalf("expected custom dynamic order [screen_grabber embedded], got %v", dyn)
	}

	// 3. Scrape must be rejected when TMDB is disabled for this library.
	recScrape := doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+created.ID+"/scrape", token, nil)
	if recScrape.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 scraping library with TMDB disabled, got %d %s", recScrape.Code, recScrape.Body.String())
	}

	// 4. Scan respects disabled local_nfo & local_images (falls back to filename title and skips poster.jpg).
	recScan := doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+created.ID+"/scan?sync=true", token, nil)
	if recScan.Code != http.StatusOK {
		t.Fatalf("sync scan failed: %d %s", recScan.Code, recScan.Body.String())
	}
	var items []model.Item
	srv.DB.Read().Where("library_id = ? AND type = ?", created.ID, "Movie").Find(&items)
	if len(items) != 1 || items[0].Name == "NFO Custom Title" {
		t.Fatalf("expected NFO ignored when local_nfo disabled, got %+v", items)
	}
	var imgCount int64
	srv.DB.Read().Model(&model.ItemImage{}).Where("item_id = ? AND source_type = ?", items[0].ID, "local").Count(&imgCount)
	if imgCount != 0 {
		t.Fatalf("expected local poster.jpg skipped when local_images disabled, got count=%d", imgCount)
	}
}
