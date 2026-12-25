package metatube

import "strings"

// normalizeLangTag lowercases and normalizes a BCP-47-like language tag so
// engine-specific mappings only need to deal with one canonical separator.
func normalizeLangTag(raw string) string {
	tag := strings.ToLower(strings.TrimSpace(raw))
	tag = strings.ReplaceAll(tag, "_", "-")
	if tag == "" || tag == "auto" {
		return tag
	}
	parts := strings.Split(tag, "-")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return strings.Join(out, "-")
}

func baseLanguageTag(tag string) string {
	if idx := strings.IndexByte(tag, '-'); idx > 0 {
		return tag[:idx]
	}
	return tag
}

func isSimplifiedChineseTag(tag string) bool {
	switch tag {
	case "zh", "zh-cn", "zh-sg", "zh-hans", "zh-hans-cn", "zh-hans-sg":
		return true
	default:
		return false
	}
}

func isTraditionalChineseTag(tag string) bool {
	switch tag {
	case "zh-tw", "zh-hk", "zh-mo", "zh-hant", "zh-hant-tw", "zh-hant-hk", "zh-hant-mo":
		return true
	default:
		return false
	}
}

// normalizeBaiduLanguage maps a language tag to Baidu Translate's language
// codes (zh, cht, en, jp, kor, ...). "auto" is preserved.
func normalizeBaiduLanguage(raw string) string {
	tag := normalizeLangTag(raw)
	if tag == "" || tag == "auto" {
		return tag
	}
	if isSimplifiedChineseTag(tag) {
		return "zh"
	}
	if isTraditionalChineseTag(tag) {
		return "cht"
	}
	switch baseLanguageTag(tag) {
	case "zh":
		return "zh"
	case "en":
		return "en"
	case "ja":
		return "jp"
	case "ko":
		return "kor"
	case "fr":
		return "fra"
	case "es":
		return "spa"
	case "pt":
		return "pt"
	case "de":
		return "de"
	case "it":
		return "it"
	case "ru":
		return "ru"
	case "ar":
		return "ara"
	case "th":
		return "th"
	default:
		return baseLanguageTag(tag)
	}
}

// normalizeGoogleLanguage maps tags to Google Cloud Translation's BCP-47
// language codes, normalizing Chinese variants to zh-CN / zh-TW.
func normalizeGoogleLanguage(raw string) string {
	tag := normalizeLangTag(raw)
	if tag == "" || tag == "auto" {
		return tag
	}
	if isSimplifiedChineseTag(tag) {
		return "zh-CN"
	}
	if isTraditionalChineseTag(tag) {
		return "zh-TW"
	}
	parts := strings.Split(tag, "-")
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == 0 {
			out = append(out, strings.ToLower(part))
			continue
		}
		if len(part) == 4 && isAlphaString(part) {
			out = append(out, strings.ToUpper(part[:1])+strings.ToLower(part[1:]))
			continue
		}
		if len(part) == 2 && isAlphaString(part) {
			out = append(out, strings.ToUpper(part))
			continue
		}
		out = append(out, strings.ToLower(part))
	}
	return strings.Join(out, "-")
}

func isAlphaString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

// normalizeDeepLTarget maps target language tags to DeepL's target_lang codes.
// DeepL requires ZH-HANS / ZH-HANT for Chinese and region-qualified uppercase
// codes such as EN-US / JA / KO.
func normalizeDeepLTarget(raw string) string {
	tag := normalizeLangTag(raw)
	if tag == "" {
		return ""
	}
	if isSimplifiedChineseTag(tag) {
		return "ZH-HANS"
	}
	if isTraditionalChineseTag(tag) {
		return "ZH-HANT"
	}
	if tag == "en" || tag == "en-us" || strings.HasPrefix(tag, "en-us-") {
		return "EN-US"
	}
	if tag == "en-gb" || strings.HasPrefix(tag, "en-gb-") {
		return "EN-GB"
	}
	base := baseLanguageTag(tag)
	switch base {
	case "pt":
		if strings.HasPrefix(tag, "pt-br") {
			return "PT-BR"
		}
		if strings.HasPrefix(tag, "pt-pt") {
			return "PT-PT"
		}
		return "PT-PT"
	case "no", "nb":
		return "NB"
	default:
		return strings.ToUpper(base)
	}
}

// normalizeDeepLSource maps source language tags to DeepL's base two-letter
// source_lang codes. Empty/auto returns "" so the caller omits source_lang.
func normalizeDeepLSource(raw string) string {
	tag := normalizeLangTag(raw)
	if tag == "" || tag == "auto" {
		return ""
	}
	if isSimplifiedChineseTag(tag) || isTraditionalChineseTag(tag) {
		return "ZH"
	}
	base := baseLanguageTag(tag)
	if base == "no" || base == "nb" {
		return "NB"
	}
	return strings.ToUpper(base)
}
