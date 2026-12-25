package metatube

import (
	"regexp"
	"strings"
)

// TemplateData holds the values available to title and tagline templates.
type TemplateData struct {
	Number   string
	Title    string
	Actor    string
	Actors   string
	Maker    string
	Label    string
	Series   string
	Year     string
	Date     string
	Director string
}

// TemplateDataFromMovie maps movie metadata onto TemplateData.
func TemplateDataFromMovie(m *Movie) TemplateData {
	if m == nil {
		return TemplateData{}
	}
	actorNames := make([]string, 0, len(m.Actors))
	firstActor := ""
	for _, a := range m.Actors {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		if firstActor == "" {
			firstActor = name
		}
		actorNames = append(actorNames, name)
	}
	date := strings.TrimSpace(m.ReleaseDate)
	year := ""
	if len(date) >= 4 {
		year = date[:4]
	}
	return TemplateData{
		Number:   m.Number,
		Title:    m.Title,
		Actor:    firstActor,
		Actors:   strings.Join(actorNames, ", "),
		Maker:    m.Maker,
		Label:    m.Label,
		Series:   m.Series,
		Year:     year,
		Date:     date,
		Director: m.Director,
	}
}

var templateTokenPattern = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// RenderTemplate renders supported placeholders and collapses excess whitespace.
func RenderTemplate(tmpl string, data TemplateData) string {
	if tmpl == "" {
		return ""
	}
	values := map[string]string{
		"number":   data.Number,
		"title":    data.Title,
		"actor":    data.Actor,
		"actors":   data.Actors,
		"maker":    data.Maker,
		"label":    data.Label,
		"series":   data.Series,
		"year":     data.Year,
		"date":     data.Date,
		"director": data.Director,
	}
	rendered := templateTokenPattern.ReplaceAllStringFunc(tmpl, func(token string) string {
		name := token[1 : len(token)-1]
		key := strings.ToLower(name)
		if v, ok := values[key]; ok {
			return v
		}
		return token
	})
	return cleanTemplateWhitespace(rendered)
}

// RenderTitleTemplate renders a movie title template.
func RenderTitleTemplate(tmpl string, data TemplateData) string {
	return RenderTemplate(tmpl, data)
}

// RenderTaglineTemplate renders a movie tagline template.
func RenderTaglineTemplate(tmpl string, data TemplateData) string {
	return RenderTemplate(tmpl, data)
}

func cleanTemplateWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
