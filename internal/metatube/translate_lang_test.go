package metatube

import "testing"

func TestTranslateLanguageCodeNormalization(t *testing.T) {
	baidu := map[string]string{
		"zh":     "zh",
		"zh-CN":  "zh",
		"zh-Hans": "zh",
		"zh-SG":  "zh",
		"zh-TW":  "cht",
		"zh-HK":  "cht",
		"zh-Hant": "cht",
		"ja":     "jp",
		"ja-JP":  "jp",
		"ko":     "kor",
		"ko-KR":  "kor",
		"en":     "en",
		"en-US":  "en",
		"auto":   "auto",
	}
	for in, want := range baidu {
		if got := normalizeBaiduLanguage(in); got != want {
			t.Errorf("normalizeBaiduLanguage(%q) = %q, want %q", in, got, want)
		}
	}

	deeplTarget := map[string]string{
		"zh":      "ZH-HANS",
		"zh-CN":   "ZH-HANS",
		"zh-Hans": "ZH-HANS",
		"zh-SG":   "ZH-HANS",
		"zh-TW":   "ZH-HANT",
		"zh-HK":   "ZH-HANT",
		"zh-Hant": "ZH-HANT",
		"en":      "EN-US",
		"en-US":   "EN-US",
		"ja":      "JA",
		"ja-JP":   "JA",
		"ko-KR":   "KO",
	}
	for in, want := range deeplTarget {
		if got := normalizeDeepLTarget(in); got != want {
			t.Errorf("normalizeDeepLTarget(%q) = %q, want %q", in, got, want)
		}
	}
	deeplSource := map[string]string{
		"zh":      "ZH",
		"zh-CN":   "ZH",
		"zh-TW":   "ZH",
		"ja-JP":   "JA",
		"en-US":   "EN",
		"en":      "EN",
		"auto":    "",
		"":        "",
	}
	for in, want := range deeplSource {
		if got := normalizeDeepLSource(in); got != want {
			t.Errorf("normalizeDeepLSource(%q) = %q, want %q", in, got, want)
		}
	}

	googleTarget := map[string]string{
		"zh-CN":   "zh-CN",
		"zh-Hans": "zh-CN",
		"zh":      "zh-CN",
		"zh-TW":   "zh-TW",
		"zh-Hant": "zh-TW",
		"en-us":   "en-US",
		"ja-jp":   "ja-JP",
	}
	for in, want := range googleTarget {
		if got := normalizeGoogleLanguage(in); got != want {
			t.Errorf("normalizeGoogleLanguage(%q) = %q, want %q", in, got, want)
		}
	}
	googleSource := map[string]string{
		"zh-CN": "zh-CN",
		"zh-TW": "zh-TW",
		"auto":  "auto",
		"":      "",
	}
	for in, want := range googleSource {
		if got := normalizeGoogleLanguage(in); got != want {
			t.Errorf("normalizeGoogleLanguage(source %q) = %q, want %q", in, got, want)
		}
	}
}
