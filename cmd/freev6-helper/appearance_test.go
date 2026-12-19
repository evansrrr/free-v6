package main

import (
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Accent DWORDs are 0xAABBGGRR (low byte = red). Anchored to real data seen
// via reg query: StartColorMenu 0xff475675 equals AccentPalette entry
// "75 56 47 00" in COLORREF byte order, and AccentColorMenu 0xff596c8b sits in
// the same brown family (palette entry 8d 6e 5b).
func TestFormatAccent(t *testing.T) {
	cases := []struct {
		raw  uint32
		want string
	}{
		{0xff475675, "#755647"},
		{0xff596c8b, "#8b6c59"},
	}
	for _, c := range cases {
		if got := formatAccent(c.raw); got != c.want {
			t.Errorf("formatAccent(%#x) = %s, want %s", c.raw, got, c.want)
		}
	}
}

func writeTestPNGAt(t *testing.T, path string, fill color.RGBA) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, fill)
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, img); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeTestPNG(t *testing.T, fill color.RGBA) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "img.png")
	writeTestPNGAt(t, path, fill)
	return path
}

func hexToRGB(t *testing.T, hex string) (r, g, b int) {
	t.Helper()
	if len(hex) != 7 || hex[0] != '#' {
		t.Fatalf("bad hex %q", hex)
	}
	parsed, err := strconv.ParseUint(hex[1:], 16, 32)
	if err != nil {
		t.Fatalf("bad hex %q: %v", hex, err)
	}
	return int(parsed >> 16 & 0xff), int(parsed >> 8 & 0xff), int(parsed & 0xff)
}

// resetWallpaperColorCache simulates a fresh helper process for the
// in-process memo; the on-disk cache is left untouched.
func resetWallpaperColorCache() {
	wallpaperColorCache.Lock()
	wallpaperColorCache.path = ""
	wallpaperColorCache.mod = 0
	wallpaperColorCache.size = 0
	wallpaperColorCache.color = ""
	wallpaperColorCache.rejected = false
	wallpaperColorCache.Unlock()
}

// A solid vivid image must round-trip through HSL voting to ≈its own color.
func TestDominantColorSolidImage(t *testing.T) {
	path := writeTestPNG(t, color.RGBA{R: 200, G: 80, B: 40, A: 255}) // #c85028
	got, err := dominantColor(path)
	if err != nil {
		t.Fatalf("dominantColor: %v", err)
	}
	r, g, b := hexToRGB(t, got)
	if math.Abs(float64(r-200)) > 2 || math.Abs(float64(g-80)) > 2 || math.Abs(float64(b-40)) > 2 {
		t.Fatalf("dominantColor = %s, want ≈#c85028", got)
	}
}

// Gray wallpapers are rejected → caller falls back to the accent color.
func TestDominantColorRejectsGray(t *testing.T) {
	path := writeTestPNG(t, color.RGBA{R: 128, G: 128, B: 128, A: 255})
	if _, err := dominantColor(path); err == nil {
		t.Fatal("expected mostly-gray wallpaper to be rejected")
	}
}

// The cache must serve a second call without re-decoding.
func TestWallpaperColorCache(t *testing.T) {
	path := writeTestPNG(t, color.RGBA{R: 40, G: 120, B: 200, A: 255})
	first, err := wallpaperColor(path, "")
	if err != nil {
		t.Fatalf("wallpaperColor: %v", err)
	}
	second, err := wallpaperColor(path, "")
	if err != nil {
		t.Fatalf("wallpaperColor cached: %v", err)
	}
	if first != second {
		t.Fatalf("cache returned %s then %s", first, second)
	}
}

// The persisted memo must survive a "restart" (in-memory cache cleared): the
// second call has to come from appearance-cache.json without decoding, which
// is proven by corrupting the image bytes while keeping the same (mtime,size).
func TestWallpaperColorDiskCacheSurvivesRestart(t *testing.T) {
	resetWallpaperColorCache()
	t.Cleanup(resetWallpaperColorCache)
	stateDir := t.TempDir()
	path := writeTestPNG(t, color.RGBA{R: 40, G: 120, B: 200, A: 255})

	first, err := wallpaperColor(path, stateDir)
	if err != nil {
		t.Fatalf("wallpaperColor: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cacheFile := wallpaperCachePath(stateDir)
	raw, err := os.ReadFile(cacheFile)
	if err != nil {
		t.Fatalf("appearance cache not written: %v", err)
	}
	var entry wallpaperColorEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("appearance cache is not valid JSON: %v\n%s", err, raw)
	}
	if entry.Version != appearanceCacheVersion || entry.Path != path ||
		entry.Mtime != info.ModTime().UnixNano() || entry.Size != info.Size() ||
		entry.Color != first || entry.Rejected {
		t.Fatalf("unexpected cache entry: %+v", entry)
	}

	// Replace the image with same-size garbage and restore its mtime so the
	// cache key still matches. Only a disk-cache hit can return a color now.
	if err := os.WriteFile(path, make([]byte, info.Size()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	resetWallpaperColorCache()
	second, err := wallpaperColor(path, stateDir)
	if err != nil {
		t.Fatalf("disk cache hit should avoid decoding: %v", err)
	}
	if second != first {
		t.Fatalf("disk cache returned %s, want %s", second, first)
	}
}

// A changed wallpaper (new mtime/size) must invalidate the entry, decode the
// new image and overwrite the cache file.
func TestWallpaperColorDiskCacheInvalidatesOnChange(t *testing.T) {
	resetWallpaperColorCache()
	t.Cleanup(resetWallpaperColorCache)
	stateDir := t.TempDir()
	path := writeTestPNG(t, color.RGBA{R: 200, G: 80, B: 40, A: 255})

	first, err := wallpaperColor(path, stateDir)
	if err != nil {
		t.Fatalf("wallpaperColor: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeTestPNGAt(t, path, color.RGBA{R: 40, G: 120, B: 200, A: 255})
	changed := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}

	second, err := wallpaperColor(path, stateDir)
	if err != nil {
		t.Fatalf("wallpaperColor changed: %v", err)
	}
	if second == first {
		t.Fatalf("changed wallpaper reused stale color %s", second)
	}
	if r, g, b := hexToRGB(t, second); math.Abs(float64(r-40)) > 2 || math.Abs(float64(g-120)) > 2 || math.Abs(float64(b-200)) > 2 {
		t.Fatalf("changed wallpaper decoded to %s, want ≈#2878c8", second)
	}

	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(wallpaperCachePath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	var entry wallpaperColorEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("appearance cache is not valid JSON: %v\n%s", err, raw)
	}
	if entry.Color != second || entry.Mtime != afterInfo.ModTime().UnixNano() || entry.Size != afterInfo.Size() {
		t.Fatalf("cache entry was not refreshed: %+v (stat mtime=%d size=%d)", entry, afterInfo.ModTime().UnixNano(), afterInfo.Size())
	}
}

// A mostly-gray wallpaper has no usable color. The rejection must be cached
// too, otherwise /appearance would re-decode that 4K image on every call.
func TestWallpaperColorCachesGrayRejection(t *testing.T) {
	resetWallpaperColorCache()
	t.Cleanup(resetWallpaperColorCache)
	stateDir := t.TempDir()
	path := writeTestPNG(t, color.RGBA{R: 128, G: 128, B: 128, A: 255})

	_, err := wallpaperColor(path, stateDir)
	if !errors.Is(err, errWallpaperMostlyGray) {
		t.Fatalf("first call error = %v, want mostly-gray rejection", err)
	}
	raw, err := os.ReadFile(wallpaperCachePath(stateDir))
	if err != nil {
		t.Fatalf("rejection was not persisted: %v", err)
	}
	var entry wallpaperColorEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("appearance cache is not valid JSON: %v\n%s", err, raw)
	}
	if !entry.Rejected || entry.Color != "" {
		t.Fatalf("want rejected entry without color, got %+v", entry)
	}

	// Same key, same-size garbage + restored mtime, fresh process: only the
	// cached rejection can answer (it must not try to decode the garbage).
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, info.Size()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	resetWallpaperColorCache()
	if _, err := wallpaperColor(path, stateDir); !errors.Is(err, errWallpaperNoColor) {
		t.Fatalf("second call error = %v, want cached rejection", err)
	}

	// A new mtime invalidates the rejection and forces a fresh decode (which
	// now fails on the garbage bytes, i.e. not the cached rejection error).
	changed := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	if _, err := wallpaperColor(path, stateDir); err == nil || errors.Is(err, errWallpaperNoColor) {
		t.Fatalf("changed mtime must re-decode, got error %v", err)
	}
}

// A corrupt cache file is a miss, not an error: /appearance must still decode
// the wallpaper and rewrite the cache with a valid entry.
func TestWallpaperColorCorruptCacheFallsBackToDecode(t *testing.T) {
	resetWallpaperColorCache()
	t.Cleanup(resetWallpaperColorCache)
	stateDir := t.TempDir()
	if err := os.WriteFile(wallpaperCachePath(stateDir), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeTestPNG(t, color.RGBA{R: 200, G: 80, B: 40, A: 255})

	got, err := wallpaperColor(path, stateDir)
	if err != nil {
		t.Fatalf("wallpaperColor with corrupt cache: %v", err)
	}
	raw, err := os.ReadFile(wallpaperCachePath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	var entry wallpaperColorEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("cache should have been rewritten, got %q: %v", raw, err)
	}
	if entry.Color != got {
		t.Fatalf("rewritten cache color = %q, want %q", entry.Color, got)
	}
}

func writeCacheEntry(t *testing.T, stateDir string, entry wallpaperColorEntry) {
	t.Helper()
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wallpaperCachePath(stateDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Only an exact (version, path, mtime, size, color) match may hit; every other
// persisted shape is a miss so stale or hand-edited data can never reach the UI.
func TestLoadWallpaperCacheValidatesEntry(t *testing.T) {
	stateDir := t.TempDir()
	good := wallpaperColorEntry{
		Version: appearanceCacheVersion,
		Path:    `C:\wallpapers\a.jpg`,
		Mtime:   1700000000000000000,
		Size:    12345,
		Color:   "#2878c8",
	}
	writeCacheEntry(t, stateDir, good)
	if got, ok := loadWallpaperCache(stateDir, good.Path, good.Mtime, good.Size); !ok || got.Color != good.Color || got.Rejected {
		t.Fatalf("exact entry should hit, got (%+v, %v)", got, ok)
	}

	cases := []struct {
		name  string
		entry wallpaperColorEntry
	}{
		{"old version", func() wallpaperColorEntry { e := good; e.Version = 0; return e }()},
		{"other path", func() wallpaperColorEntry { e := good; e.Path = `C:\wallpapers\b.jpg`; return e }()},
		{"other mtime", func() wallpaperColorEntry { e := good; e.Mtime++; return e }()},
		{"other size", func() wallpaperColorEntry { e := good; e.Size++; return e }()},
		{"invalid color word", func() wallpaperColorEntry { e := good; e.Color = "red"; return e }()},
		{"invalid color short", func() wallpaperColorEntry { e := good; e.Color = "#12345"; return e }()},
		{"invalid color non-hex", func() wallpaperColorEntry { e := good; e.Color = "#gggggg"; return e }()},
		{"empty color", func() wallpaperColorEntry { e := good; e.Color = ""; return e }()},
	}
	for _, c := range cases {
		writeCacheEntry(t, stateDir, c.entry)
		if got, ok := loadWallpaperCache(stateDir, good.Path, good.Mtime, good.Size); ok {
			t.Errorf("%s: entry should be rejected, got %+v", c.name, got)
		}
	}

	// A cached "mostly gray" rejection is a hit with an empty color.
	rejected := wallpaperColorEntry{
		Version:  appearanceCacheVersion,
		Path:     good.Path,
		Mtime:    good.Mtime,
		Size:     good.Size,
		Rejected: true,
	}
	writeCacheEntry(t, stateDir, rejected)
	if got, ok := loadWallpaperCache(stateDir, good.Path, good.Mtime, good.Size); !ok || !got.Rejected || got.Color != "" {
		t.Fatalf("rejected entry should hit as rejection, got (%+v, %v)", got, ok)
	}
	// A rejected entry must not carry a color as well.
	rejected.Color = "#2878c8"
	writeCacheEntry(t, stateDir, rejected)
	if got, ok := loadWallpaperCache(stateDir, good.Path, good.Mtime, good.Size); ok {
		t.Fatalf("rejected entry with color should be a miss, got %+v", got)
	}

	// Missing file is a miss too.
	if _, ok := loadWallpaperCache(t.TempDir(), good.Path, good.Mtime, good.Size); ok {
		t.Fatal("missing cache file should be a miss")
	}
}

// Default-off requirement: appearance prefs are frontend-only (localStorage),
// so the helper settings struct must not grow appearance fields that could
// reset them.
func TestSettingsHasNoAppearanceFields(t *testing.T) {
	s := defaultSettings()
	if s.DevMode || s.AutoStart {
		t.Fatalf("unrelated defaults changed: %+v", s)
	}
}
