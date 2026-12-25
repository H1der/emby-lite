package scraper

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"emby-lite/internal/model"
)

type fakeMetadataProvider struct {
	id   string
	name string
}

func (f fakeMetadataProvider) ID() string   { return f.id }
func (f fakeMetadataProvider) Name() string { return f.name }
func (f fakeMetadataProvider) Search(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
	return nil, nil
}
func (f fakeMetadataProvider) Fetch(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
	return &MetadataResult{Provider: f.id, ProviderItemID: req.ProviderItemID}, nil
}

type fakeImageProvider struct {
	id   string
	name string
}

func (f fakeImageProvider) ID() string   { return f.id }
func (f fakeImageProvider) Name() string { return f.name }
func (f fakeImageProvider) FetchImages(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
	return nil, nil
}

func TestMetadataProviderRegistry(t *testing.T) {
	reg := NewMetadataProviderRegistry()
	if err := reg.Register(nil); !errors.Is(err, ErrProviderIDRequired) {
		t.Fatalf("Register(nil) = %v, want ErrProviderIDRequired", err)
	}
	if err := reg.Register(fakeMetadataProvider{id: "  "}); !errors.Is(err, ErrProviderIDRequired) {
		t.Fatalf("Register(empty id) = %v, want ErrProviderIDRequired", err)
	}
	if err := reg.Register(fakeMetadataProvider{id: "tmdb", name: "TMDB"}); err != nil {
		t.Fatalf("register tmdb: %v", err)
	}
	if err := reg.Register(fakeMetadataProvider{id: "metatube", name: "MetaTube"}); err != nil {
		t.Fatalf("register metatube: %v", err)
	}
	if got := reg.IDs(); !reflect.DeepEqual(got, []string{"metatube", "tmdb"}) {
		t.Fatalf("IDs() = %v", got)
	}
	if p, ok := reg.Get(" METATUBE "); !ok || p.Name() != "MetaTube" {
		t.Fatalf("Get() = %v, %v", p, ok)
	}
	if _, ok := reg.Get("missing"); ok {
		t.Fatalf("Get(missing) should fail")
	}

	// Replacement by normalized ID.
	if err := reg.Register(fakeMetadataProvider{id: "tmdb", name: "TMDB v2"}); err != nil {
		t.Fatalf("replace tmdb: %v", err)
	}
	if p, ok := reg.Get("tmdb"); !ok || p.Name() != "TMDB v2" {
		t.Fatalf("replaced provider = %v, %v", p, ok)
	}

	ordered := reg.Ordered([]string{"TMDB", "metatube", "tmdb", "unknown"}, []string{"metatube", "ghost"})
	if len(ordered) != 2 || ordered[0].ID() != "metatube" || ordered[1].ID() != "tmdb" {
		t.Fatalf("Ordered() = %v", ordered)
	}
	if got := reg.Ordered(nil, []string{"tmdb"}); len(got) != 0 {
		t.Fatalf("Ordered(no enabled) = %v", got)
	}
	if got := reg.Ordered([]string{"missing"}, nil); len(got) != 0 {
		t.Fatalf("Ordered(unregistered) = %v", got)
	}

	reg.Unregister("TMDB")
	if _, ok := reg.Get("tmdb"); ok {
		t.Fatalf("Unregister should remove provider")
	}
}

func TestImageProviderRegistry(t *testing.T) {
	reg := NewImageProviderRegistry()
	if err := reg.Register(nil); !errors.Is(err, ErrProviderIDRequired) {
		t.Fatalf("Register(nil) = %v", err)
	}
	if err := reg.Register(fakeImageProvider{id: ""}); !errors.Is(err, ErrProviderIDRequired) {
		t.Fatalf("Register(empty id) = %v", err)
	}
	for _, id := range []string{"tmdb", "metatube"} {
		if err := reg.Register(fakeImageProvider{id: id, name: id}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	if got := reg.IDs(); !reflect.DeepEqual(got, []string{"metatube", "tmdb"}) {
		t.Fatalf("IDs() = %v", got)
	}
	ordered := reg.Ordered([]string{"tmdb", "metatube"}, []string{"metatube"})
	if len(ordered) != 2 || ordered[0].ID() != "metatube" || ordered[1].ID() != "tmdb" {
		t.Fatalf("Ordered() = %v", ordered)
	}
	reg.Unregister("metatube")
	if _, ok := reg.Get("metatube"); ok {
		t.Fatalf("Unregister should remove provider")
	}
}

func TestServiceProviderOptions(t *testing.T) {
	svc := NewService(nil)
	if err := svc.RegisterMetadataProvider(fakeMetadataProvider{id: "tmdb", name: "TMDB"}); err != nil {
		t.Fatalf("register metadata provider: %v", err)
	}
	if err := svc.RegisterMetadataProvider(fakeMetadataProvider{id: "metatube", name: "MetaTube"}); err != nil {
		t.Fatalf("register metadata provider: %v", err)
	}
	if err := svc.RegisterImageProvider(fakeImageProvider{id: "tmdb", name: "TMDB"}); err != nil {
		t.Fatalf("register image provider: %v", err)
	}
	if err := svc.RegisterImageProvider(fakeImageProvider{id: "metatube", name: "MetaTube"}); err != nil {
		t.Fatalf("register image provider: %v", err)
	}
	if p, ok := svc.MetadataProvider("METATUBE"); !ok || p.Name() != "MetaTube" {
		t.Fatalf("MetadataProvider = %v, %v", p, ok)
	}
	if p, ok := svc.ImageProvider("tmdb"); !ok || p.Name() != "TMDB" {
		t.Fatalf("ImageProvider = %v, %v", p, ok)
	}

	opts := model.LibraryMetadataOptions{
		MetadataFetchers:     []string{"tmdb", "metatube"},
		MetadataFetcherOrder: []string{"metatube"},
		ImageFetchers:        []string{"tmdb", "metatube"},
		ImageFetcherOrder:    []string{"metatube"},
	}
	metaProviders := svc.MetadataProvidersForOptions(opts)
	if len(metaProviders) != 2 || metaProviders[0].ID() != "metatube" || metaProviders[1].ID() != "tmdb" {
		t.Fatalf("MetadataProvidersForOptions = %v", metaProviders)
	}
	imageProviders := svc.ImageProvidersForOptions(opts)
	if len(imageProviders) != 2 || imageProviders[0].ID() != "metatube" || imageProviders[1].ID() != "tmdb" {
		t.Fatalf("ImageProvidersForOptions = %v", imageProviders)
	}
	if got := svc.MetadataProvidersForOptions(model.LibraryMetadataOptions{}); len(got) != 0 {
		t.Fatalf("expected no providers without enabled fetchers, got %v", got)
	}
	if p, ok := svc.MetadataProvider(""); ok || p != nil {
		t.Fatalf("empty id should not resolve provider")
	}
}
