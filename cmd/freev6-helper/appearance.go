package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/yourname/freev6/internal/fsutil"
)

// formatAccent renders a Windows accent DWORD (0xAABBGGRR, low byte = red).
// Verified against AccentPalette on this machine: StartColorMenu 0xff475675
// equals palette entry "75 56 47 00" (COLORREF byte order) → #755647.
func formatAccent(raw uint32) string {
	return fmt.Sprintf("#%02x%02x%02x", raw&0xff, (raw>>8)&0xff, (raw>>16)&0xff)
}

func accentColor() (string, error) {
	raw, err := readAccentColor()
	if err != nil {
		return "", err
	}
	return formatAccent(raw), nil
}

// dominantColor 的"确定性拒绝"：图片能解码，但采样后没有可用的主色。结果只
// 取决于图片内容，可以安全缓存（否则灰壁纸每次 /appearance 都会重解码 4K
// 图）；打开/解码失败不缓存，可能只是暂时的文件占用。
var (
	errWallpaperTooSmall     = errors.New("wallpaper too small")
	errWallpaperTooFewPixels = errors.New("wallpaper has too few usable pixels")
	errWallpaperMostlyGray   = errors.New("wallpaper is mostly gray")
	errWallpaperNoColor      = errors.New("wallpaper has no usable dominant color (cached)")
)

func isWallpaperRejection(err error) bool {
	return errors.Is(err, errWallpaperTooSmall) ||
		errors.Is(err, errWallpaperTooFewPixels) ||
		errors.Is(err, errWallpaperMostlyGray)
}

// appearanceCacheFile is the on-disk memo for the wallpaper's dominant color,
// stored under <root>/state so a helper restart does not decode a 4K wallpaper
// again (the decode is the only expensive part of /appearance: ~386 ms cold).
const appearanceCacheFile = "appearance-cache.json"

// appearanceCacheVersion invalidates persisted colors if dominantColor's
// algorithm changes: bump it whenever the sampled color could differ.
const appearanceCacheVersion = 1

// wallpaperColorEntry is the key + value persisted in appearance-cache.json.
// The key is exactly what the in-memory cache used: wallpaper path and its
// (mtime, size) stamp. Any change misses and triggers a fresh decode, whose
// result overwrites the entry. Rejected marks a wallpaper that decoded fine but
// had no usable dominant color (mostly gray): /appearance then falls back to
// the accent color without decoding the same image again.
type wallpaperColorEntry struct {
	Version  int    `json:"version"`
	Path     string `json:"path"`
	Mtime    int64  `json:"mtime"`
	Size     int64  `json:"size"`
	Color    string `json:"color"`
	Rejected bool   `json:"rejected,omitempty"`
}

func wallpaperCachePath(stateDir string) string {
	return filepath.Join(stateDir, appearanceCacheFile)
}

// validCachedColor only accepts the #rrggbb shape dominantColor produces;
// anything else (hand-edited/corrupted cache) is treated as a miss.
func validCachedColor(color string) bool {
	if len(color) != 7 || color[0] != '#' {
		return false
	}
	for i := 1; i < len(color); i++ {
		c := color[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// loadWallpaperCache returns the stored entry only when it is for this cache
// version and matches path + (mtime, size) exactly. A valid entry is either a
// color or a cached "no usable color" rejection. Missing, stale or corrupt
// files are plain misses.
func loadWallpaperCache(stateDir, path string, mtime, size int64) (wallpaperColorEntry, bool) {
	var entry wallpaperColorEntry
	data, err := os.ReadFile(wallpaperCachePath(stateDir))
	if err != nil {
		return entry, false
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return wallpaperColorEntry{}, false
	}
	if entry.Version != appearanceCacheVersion || entry.Path != path ||
		entry.Mtime != mtime || entry.Size != size {
		return wallpaperColorEntry{}, false
	}
	if entry.Rejected {
		if entry.Color != "" {
			return wallpaperColorEntry{}, false
		}
		return entry, true
	}
	if !validCachedColor(entry.Color) {
		return wallpaperColorEntry{}, false
	}
	return entry, true
}

// saveWallpaperCache persists the color memo. Best effort: a failed cache write
// must never fail /appearance; it only costs one extra decode next launch.
func saveWallpaperCache(stateDir string, entry wallpaperColorEntry) {
	entry.Version = appearanceCacheVersion
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(wallpaperCachePath(stateDir), append(data, '\n'), 0o600)
}

// wallpaperColor caches dominantColor per (path, mtime, size) so the status UI
// does not re-decode a 4K wallpaper on every palette re-derive. With a
// non-empty stateDir the memo is also persisted to state/appearance-cache.json:
// the first /appearance call after a helper restart only stats the wallpaper,
// reads the JSON and queries the registry instead of decoding the image.
var wallpaperColorCache struct {
	sync.Mutex
	path     string
	mod      int64
	size     int64
	color    string
	rejected bool
}

func wallpaperColor(path, stateDir string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	mtime, size := info.ModTime().UnixNano(), info.Size()
	wallpaperColorCache.Lock()
	defer wallpaperColorCache.Unlock()
	if wallpaperColorCache.path == path &&
		wallpaperColorCache.mod == mtime &&
		wallpaperColorCache.size == size &&
		(wallpaperColorCache.color != "" || wallpaperColorCache.rejected) {
		if wallpaperColorCache.rejected {
			return "", errWallpaperNoColor
		}
		return wallpaperColorCache.color, nil
	}
	if stateDir != "" {
		if entry, ok := loadWallpaperCache(stateDir, path, mtime, size); ok {
			wallpaperColorCache.path = path
			wallpaperColorCache.mod = mtime
			wallpaperColorCache.size = size
			wallpaperColorCache.color = entry.Color
			wallpaperColorCache.rejected = entry.Rejected
			if entry.Rejected {
				return "", errWallpaperNoColor
			}
			return entry.Color, nil
		}
	}
	color, err := dominantColor(path)
	if err != nil {
		if isWallpaperRejection(err) {
			// 记住"这张图没有可用主色"：灰壁纸的 accent 回退无需每次重解码。
			wallpaperColorCache.path = path
			wallpaperColorCache.mod = mtime
			wallpaperColorCache.size = size
			wallpaperColorCache.color = ""
			wallpaperColorCache.rejected = true
			if stateDir != "" {
				saveWallpaperCache(stateDir, wallpaperColorEntry{Path: path, Mtime: mtime, Size: size, Rejected: true})
			}
		}
		return "", err
	}
	wallpaperColorCache.path = path
	wallpaperColorCache.mod = mtime
	wallpaperColorCache.size = size
	wallpaperColorCache.color = color
	wallpaperColorCache.rejected = false
	if stateDir != "" {
		saveWallpaperCache(stateDir, wallpaperColorEntry{Path: path, Mtime: mtime, Size: size, Color: color})
	}
	return color, nil
}

// dominantColor samples the image and votes on hue (weighted by saturation),
// saturation and mid-luminance. Near-black/near-white pixels are ignored, and
// wallpapers without meaningful chroma are rejected so the accent fallback can
// take over (rejection uses average saturation of the usable pixels — bright
// skies/backgrounds must not count against it).
func dominantColor(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	img, _, err := image.Decode(file)
	if err != nil {
		return "", fmt.Errorf("decode wallpaper: %w", err)
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < 4 || height < 4 {
		return "", fmt.Errorf("%w: %dx%d", errWallpaperTooSmall, width, height)
	}
	// ~200x200 samples max keeps 4K wallpapers cheap
	step := int(math.Sqrt(float64(width*height) / 40000.0))
	if step < 1 {
		step = 1
	}

	var sumSin, sumCos, sumSat, sumSatWeight, sumLumWeighted, sumLumWeight, sumS float64
	var kept int
	for y := bounds.Min.Y; y < bounds.Max.Y; y += step {
		for x := bounds.Min.X; x < bounds.Max.X; x += step {
			r, g, b, _ := img.At(x, y).RGBA()
			h, s, l := rgbToHSL(float64(r>>8), float64(g>>8), float64(b>>8))
			if l < 0.10 || l > 0.97 {
				continue
			}
			kept++
			sumS += s
			if s > 0.10 {
				rad := h * math.Pi / 180
				weight := s * s
				sumSin += math.Sin(rad) * weight
				sumCos += math.Cos(rad) * weight
				sumSat += s * weight
				sumSatWeight += weight
			}
			lw := l * (1 - l) // mid-tones vote strongest for luminance
			sumLumWeighted += l * lw
			sumLumWeight += lw
		}
	}
	if kept < 16 {
		return "", fmt.Errorf("%w: only %d usable samples", errWallpaperTooFewPixels, kept)
	}
	if avgS := sumS / float64(kept); avgS < 0.05 || sumSatWeight == 0 {
		return "", fmt.Errorf("%w (avg saturation %.3f)", errWallpaperMostlyGray, avgS)
	}
	hue := math.Atan2(sumSin, sumCos) * 180 / math.Pi
	if hue < 0 {
		hue += 360
	}
	lum := 0.5
	if sumLumWeight > 0 {
		lum = sumLumWeighted / sumLumWeight
	}
	return hslToHex(hue, sumSat/sumSatWeight, lum), nil
}

func rgbToHSL(r, g, b float64) (h, s, l float64) {
	r, g, b = r/255, g/255, b/255
	max := math.Max(r, math.Max(g, b))
	min := math.Min(r, math.Min(g, b))
	l = (max + min) / 2
	if max == min {
		return 0, 0, l
	}
	delta := max - min
	if l > 0.5 {
		s = delta / (2 - max - min)
	} else {
		s = delta / (max + min)
	}
	switch max {
	case r:
		h = (g - b) / delta
		if g < b {
			h += 6
		}
	case g:
		h = (b-r)/delta + 2
	default:
		h = (r-g)/delta + 4
	}
	h *= 60
	return h, s, l
}

func hslToHex(h, s, l float64) string {
	if s == 0 {
		value := uint8(math.Round(l * 255))
		return fmt.Sprintf("#%02x%02x%02x", value, value, value)
	}
	q := l
	if l < 0.5 {
		q = l * (1 + s)
	} else {
		q = l + s - l*s
	}
	p := 2*l - q
	hh := h / 360
	hue := func(t float64) float64 {
		if t < 0 {
			t += 1
		}
		if t > 1 {
			t -= 1
		}
		if t < 1.0/6 {
			return p + (q-p)*6*t
		}
		if t < 1.0/2 {
			return q
		}
		if t < 2.0/3 {
			return p + (q-p)*(2.0/3-t)*6
		}
		return p
	}
	return fmt.Sprintf("#%02x%02x%02x",
		uint8(math.Round(hue(hh+1.0/3)*255)),
		uint8(math.Round(hue(hh)*255)),
		uint8(math.Round(hue(hh-1.0/3)*255)),
	)
}

// appearance resolves the dynamic-color seed: wallpaper dominant color first,
// Windows accent color as fallback. GET /api/v1/appearance
func (h *helper) appearance(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	accent, accentErr := accentColor()
	color, source := "", ""
	if path, pathErr := readWallpaperPath(); pathErr == nil && path != "" {
		if wallColor, wallErr := wallpaperColor(path, filepath.Join(h.root, "state")); wallErr == nil {
			color, source = wallColor, "wallpaper"
		}
	}
	if color == "" && accentErr == nil {
		color, source = accent, "accent"
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok":     true,
		"source": source,
		"color":  color,
		"accent": accent,
	})
}
