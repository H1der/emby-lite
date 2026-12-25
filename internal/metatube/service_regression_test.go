package metatube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestRefreshActorMergesConcurrentProviderIDsAndKeepsConcurrentColumns(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/actors/search":
			_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"a1","name":"Concurrent"}]}`))
		case "/v1/actors/avmoo/a1":
			once.Do(func() { close(entered) })
			<-release
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"a1","name":"Concurrent","overview":"metatube bio"}}`))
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
	cfg.EnableRealActorNames = false
	saveServiceTestConfig(t, svc, cfg)
	if err := db.Gorm.Create(&model.Person{
		ID:              "p-concurrent",
		Name:            "Concurrent",
		ProviderIDsJSON: "",
	}).Error; err != nil {
		t.Fatalf("create person: %v", err)
	}

	type result struct {
		updated bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		updated, err := svc.RefreshActor(context.Background(), "p-concurrent", true)
		done <- result{updated: updated, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatalf("actor detail request was not reached")
	}

	concurrent := map[string]any{
		"provider_ids_json": `{"TMDB":"tmdb-123"}`,
		"premiere_date":     "1975-01-02",
		"overview":          "concurrent overview",
	}
	if err := db.Gorm.Model(&model.Person{}).Where("id = ?", "p-concurrent").Updates(concurrent).Error; err != nil {
		t.Fatalf("concurrent TMDB update: %v", err)
	}
	close(release)
	var res result
	select {
	case res = <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("actor refresh did not finish")
	}
	if res.err != nil || !res.updated {
		t.Fatalf("actor refresh result: updated=%v err=%v", res.updated, res.err)
	}

	var person model.Person
	if err := db.Gorm.Where("id = ?", "p-concurrent").First(&person).Error; err != nil {
		t.Fatalf("load person: %v", err)
	}
	if person.PremiereDate != "1975-01-02" {
		t.Fatalf("refresh overwrote concurrent premiere date: %q", person.PremiereDate)
	}
	if person.Overview != "metatube bio" {
		t.Fatalf("refresh did not update changed overview column: %q", person.Overview)
	}
	var pids map[string]string
	if err := json.Unmarshal([]byte(person.ProviderIDsJSON), &pids); err != nil {
		t.Fatalf("decode merged provider ids %q: %v", person.ProviderIDsJSON, err)
	}
	if pids["TMDB"] != "tmdb-123" || pids["MetaTube"] != "avmoo:a1" {
		t.Fatalf("provider ids were not merged with concurrent update: %v", pids)
	}
}

func TestRefreshActorBirthdayUsesOnlyBirthdayOrBirthDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/actors/search":
			switch q := r.URL.Query().Get("q"); q {
			case "DebutOnly":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"d1","name":"DebutOnly"}]}`))
			case "BirthDateOnly":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"b1","name":"BirthDateOnly"}]}`))
			case "BothDates":
				_, _ = w.Write([]byte(`{"actors":[{"provider":"avmoo","id":"x1","name":"BothDates"}]}`))
			default:
				_, _ = w.Write([]byte(`{"actors":[]}`))
			}
		case "/v1/actors/avmoo/d1":
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"d1","name":"DebutOnly","overview":"debut bio","debut_date":"2005-06-07","premiere_date":"2001-01-01"}}`))
		case "/v1/actors/avmoo/b1":
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"b1","name":"BirthDateOnly","overview":"birth bio","birth_date":"1985-09-10","debut_date":"2005-06-07"}}`))
		case "/v1/actors/avmoo/x1":
			_, _ = w.Write([]byte(`{"actor":{"provider":"avmoo","id":"x1","name":"BothDates","overview":"both bio","birthday":"1990-02-03","birth_date":"1985-09-10","debut_date":"2005-06-07"}}`))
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
	cfg.EnableRealActorNames = false
	saveServiceTestConfig(t, svc, cfg)

	for _, person := range []model.Person{
		{ID: "p-debut", Name: "DebutOnly"},
		{ID: "p-birth", Name: "BirthDateOnly"},
		{ID: "p-both", Name: "BothDates"},
	} {
		if err := db.Gorm.Create(&person).Error; err != nil {
			t.Fatalf("create person %s: %v", person.ID, err)
		}
	}

	assertBirthday := func(id, wantOverview, wantPremiere string) {
		t.Helper()
		updated, err := svc.RefreshActor(context.Background(), id, true)
		if err != nil || !updated {
			t.Fatalf("refresh %s: updated=%v err=%v", id, updated, err)
		}
		var person model.Person
		if err := db.Gorm.Where("id = ?", id).First(&person).Error; err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		if person.Overview != wantOverview {
			t.Fatalf("%s overview = %q, want %q", id, person.Overview, wantOverview)
		}
		if person.PremiereDate != wantPremiere {
			t.Fatalf("%s PremiereDate = %q, want %q", id, person.PremiereDate, wantPremiere)
		}
	}
	assertBirthday("p-debut", "debut bio", "")
	assertBirthday("p-birth", "birth bio", "1985-09-10")
	assertBirthday("p-both", "both bio", "1990-02-03")
}
