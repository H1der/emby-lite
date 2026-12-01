package monitor

import (
	"os"
	"path/filepath"
	"strings"
)

// Directory names ignored by Jellyfin's IgnorePatterns.cs.
var ignoredDirNames = map[string]bool{
	"metadata":                  true,
	"ps3_update":                true,
	"ps3_vprm":                  true,
	"extrafanart":               true,
	"extrathumbs":               true,
	".actors":                   true,
	".wd_tv":                    true,
	"lost+found":                true,
	"subs":                      true,
	".snapshots":                true,
	".snapshot":                 true,
	"temprec":                   true,
	"tempsbe":                   true,
	"eadir":                     true,
	"@eadir":                    true,
	"#recycle":                  true,
	"@recycle":                  true,
	".@__thumb":                 true,
	"$recycle.bin":              true,
	"system volume information": true,
	".grab":                     true,
	".zfs":                      true,
	"sample":                    true,
	"minta":                     true,
}

// Exact filenames ignored by Jellyfin's IgnorePatterns.cs.
var ignoredFileNames = map[string]bool{
	"small.jpg":    true,
	"albumart.jpg": true,
	"thumbs.db":    true,
	"desktop.ini":  true,
	".ds_store":    true,
}

// Temporary / partial download suffixes ignored until finalized/renamed.
var ignoredExtensions = map[string]bool{
	".bts":         true,
	".sync":        true,
	".part":        true,
	".tmp":         true,
	".temp":        true,
	".crdownload":  true,
	".downloading": true,
	".!qb":         true,
	".aria2":       true,
}

// ShouldIgnoreDirName reports whether a single directory segment should be ignored (Jellyfin IgnorePatterns).
func ShouldIgnoreDirName(name string) bool {
	if name == "" {
		return false
	}
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") {
		return true
	}
	if ignoredDirNames[lower] {
		return true
	}
	if strings.HasSuffix(lower, ".trickplay") {
		return true
	}
	return false
}

// ShouldIgnorePath mirrors Jellyfin's IgnorePatterns.ShouldIgnore + partial-download guards.
func ShouldIgnorePath(p string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	if cleaned == "" || cleaned == "." {
		return true
	}
	parts := strings.Split(filepath.ToSlash(cleaned), "/")
	for i, seg := range parts {
		if seg == "" {
			continue
		}
		// Skip drive letter segment on Windows (e.g. "D:").
		if i == 0 && len(seg) == 2 && seg[1] == ':' {
			continue
		}
		isLast := i == len(parts)-1
		lower := strings.ToLower(seg)

		// Unix hidden files / directories (except ".ignore" itself, which affects visibility).
		if strings.HasPrefix(lower, ".") {
			if isLast && lower == ".ignore" {
				return false
			}
			return true
		}
		if strings.HasSuffix(lower, ".trickplay") {
			return true
		}
		if !isLast {
			if ignoredDirNames[lower] {
				return true
			}
			continue
		}

		// Final segment (could be file or directory).
		if ignoredDirNames[lower] || ignoredFileNames[lower] {
			return true
		}
		ext := strings.ToLower(filepath.Ext(lower))
		if ignoredExtensions[ext] {
			return true
		}
		// Sample / minta files (e.g. sample.mkv, movie.sample.mp4, minta.mkv) matching Jellyfin IgnorePatterns.
		if isSampleFileName(lower, ext) {
			return true
		}
	}
	return false
}

func isSampleFileName(lowerName, ext string) bool {
	if ext == "" || len(ext) > 6 {
		return false
	}
	stem := strings.TrimSuffix(lowerName, ext)
	if stem == "sample" || stem == "minta" {
		return true
	}
	if strings.HasSuffix(stem, ".sample") || strings.HasSuffix(stem, ".minta") {
		return true
	}
	return false
}

// HasDotIgnoreAncestor reports whether any directory from dir up to stopRoot (inclusive) contains a .ignore file.
func HasDotIgnoreAncestor(path, stopRoot string) bool {
	cur := filepath.Clean(path)
	stop := filepath.Clean(stopRoot)
	// If path is a file (or doesn't exist), start checking from its parent directory unless it's an existing dir.
	if fi, err := os.Stat(cur); err != nil || !fi.IsDir() {
		cur = filepath.Dir(cur)
	}
	for {
		if _, err := os.Stat(filepath.Join(cur, ".ignore")); err == nil {
			return true
		}
		if samePathFold(cur, stop) {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return false
}
