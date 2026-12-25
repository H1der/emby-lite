package metatube

import "testing"

func TestRenderTemplatePlaceholders(t *testing.T) {
	data := TemplateData{
		Number:   "IPX-123",
		Title:    "Some Title",
		Actor:    "Alice",
		Actors:   "Alice, Bob",
		Maker:    "Maker",
		Label:    "Label",
		Series:   "Series",
		Year:     "2024",
		Date:     "2024-05-06",
		Director: "Dir",
	}
	tmpl := "{number} {title} {actor} {actors} {maker} {label} {series} {year} {date} {director}"
	want := "IPX-123 Some Title Alice Alice, Bob Maker Label Series 2024 2024-05-06 Dir"
	if got := RenderTemplate(tmpl, data); got != want {
		t.Fatalf("RenderTemplate() = %q, want %q", got, want)
	}
	if got := RenderTitleTemplate("  {number}   {title}  ", data); got != "IPX-123 Some Title" {
		t.Fatalf("RenderTitleTemplate() = %q", got)
	}
	if got := RenderTaglineTemplate("{series}", data); got != "Series" {
		t.Fatalf("RenderTaglineTemplate() = %q", got)
	}
}

func TestRenderTemplateUnknownAndMissingValues(t *testing.T) {
	data := TemplateData{Number: "ABC-001", Title: "Title", Actors: "Alice  Bob"}
	if got := RenderTemplate("{number} {title} {unknown}", data); got != "ABC-001 Title {unknown}" {
		t.Fatalf("unknown token should be preserved, got %q", got)
	}
	if got := RenderTemplate("  {number}\n\t{title}  ", data); got != "ABC-001 Title" {
		t.Fatalf("whitespace should be collapsed, got %q", got)
	}
	if got := RenderTemplate("{number} {series}", data); got != "ABC-001" {
		t.Fatalf("missing placeholder should collapse whitespace, got %q", got)
	}
	if got := RenderTemplate("", data); got != "" {
		t.Fatalf("empty template should return empty string")
	}
}

func TestTemplateDataFromMovie(t *testing.T) {
	m := &Movie{
		Number:      "IPX-123",
		Title:       "Title",
		Maker:       "Maker",
		Label:       "Label",
		Series:      "Series",
		Director:    "Dir",
		ReleaseDate: "2023-07-08",
		Actors: []ActorRef{
			{Name: "Alice"},
			{Name: " "},
			{Name: "Bob"},
		},
	}
	data := TemplateDataFromMovie(m)
	if data.Number != "IPX-123" || data.Title != "Title" || data.Actor != "Alice" ||
		data.Actors != "Alice, Bob" || data.Maker != "Maker" || data.Label != "Label" ||
		data.Series != "Series" || data.Year != "2023" || data.Date != "2023-07-08" || data.Director != "Dir" {
		t.Fatalf("unexpected TemplateData: %+v", data)
	}
	if got := RenderTitleTemplate("{number} {title}", data); got != "IPX-123 Title" {
		t.Fatalf("render from movie = %q", got)
	}
	if got := TemplateDataFromMovie(nil); got != (TemplateData{}) {
		t.Fatalf("nil movie should produce empty TemplateData, got %+v", got)
	}
}
