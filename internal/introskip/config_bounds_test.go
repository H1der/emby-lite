package introskip

import "testing"

func TestIntroSkipConfigNormalizeBoundsAndZeroSemantics(t *testing.T) {
	zero := NewService(openTestDB(t), t.TempDir(), "")
	saved, err := zero.SavePublicConfig(PublicConfig{})
	if err != nil {
		t.Fatalf("SavePublicConfig zeros: %v", err)
	}
	if saved.SubmitWindowDays != 0 {
		t.Fatalf("submit_window_days=0 must be preserved (unlimited), got %d", saved.SubmitWindowDays)
	}
	if saved.IntroDetectionFingerprintMinutes != 10 || saved.IntroDetectionMaxConcurrentCount != 1 ||
		saved.MinOpeningPlotDurationSeconds != 60 || saved.MaxIntroDurationSeconds != 180 || saved.MaxCreditsDurationSeconds != 360 {
		t.Fatalf("zero numeric fields should normalize to defaults, got %+v", saved)
	}
	if got := zero.GetPublicConfig(); got.SubmitWindowDays != 0 {
		t.Fatalf("reloaded submit_window_days: want 0, got %d", got.SubmitWindowDays)
	}

	clamped, err := zero.SavePublicConfig(PublicConfig{
		IntroDetectionFingerprintMinutes: 1,
		IntroDetectionMaxConcurrentCount: 99,
		MinOpeningPlotDurationSeconds:    5,
		MaxIntroDurationSeconds:          1000,
		MaxCreditsDurationSeconds:        5,
		SubmitWindowDays:                 99999,
	})
	if err != nil {
		t.Fatalf("SavePublicConfig clamp: %v", err)
	}
	if clamped.IntroDetectionFingerprintMinutes != 2 || clamped.IntroDetectionMaxConcurrentCount != 10 ||
		clamped.MinOpeningPlotDurationSeconds != 30 || clamped.MaxIntroDurationSeconds != 600 ||
		clamped.MaxCreditsDurationSeconds != 10 || clamped.SubmitWindowDays != 3650 {
		t.Fatalf("unexpected upper/lower clamps: %+v", clamped)
	}

	neg, err := zero.SavePublicConfig(PublicConfig{SubmitWindowDays: -1, MaxIntroDurationSeconds: -5, MaxCreditsDurationSeconds: 10})
	if err != nil {
		t.Fatalf("SavePublicConfig negative: %v", err)
	}
	if neg.SubmitWindowDays != 0 || neg.MaxIntroDurationSeconds != 10 || neg.MaxCreditsDurationSeconds != 10 {
		t.Fatalf("unexpected negative/boundary normalization: %+v", neg)
	}
	if got := zero.GetPublicConfig(); got.MaxIntroDurationSeconds != 10 || got.SubmitWindowDays != 0 {
		t.Fatalf("boundary values did not persist: %+v", got)
	}
}
