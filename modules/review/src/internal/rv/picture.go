package rv

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	_ "image/jpeg" // read by image.Decode
	_ "image/png"  // read by image.Decode
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// maxPixels bounds what one picture may unfold to in memory.
const maxPixels = 50_000_000

// Picture is one kept file in the directory of its item.
type Picture struct {
	File  string `json:"file"`
	Type  string `json:"type"`
	W     int    `json:"w"`
	H     int    `json:"h"`
	Bytes int    `json:"bytes"`
}

var extensions = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}

// inspect tells type and size from the bytes; a name or a claimed type is never believed.
func inspect(b []byte, maxMB int) (Picture, error) {
	p := Picture{Bytes: len(b)}
	if len(b) > maxMB<<20 {
		return p, fail("invalid", "the picture is %.1f MB large; %d MB is the most (pictures.max_mb)", float64(len(b))/(1<<20), maxMB)
	}
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		p.Type = "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		p.Type = "image/jpeg"
	case len(b) >= 30 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		p.Type = "image/webp"
		p.W, p.H = webpSize(b)
	default:
		return p, fail("invalid", "not a PNG, JPEG or WebP picture")
	}
	if p.Type != "image/webp" {
		c, _, err := image.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			return p, fail("invalid", "the picture is damaged: %v", err)
		}
		p.W, p.H = c.Width, c.Height
	}
	if p.W < 1 || p.H < 1 {
		return p, fail("invalid", "the picture is damaged: it has no size")
	}
	if p.W > maxPixels/p.H {
		return p, fail("invalid", "the picture has %d × %d pixels; %d million is the most", p.W, p.H, maxPixels/1_000_000)
	}
	return p, nil
}

// webpSize reads the size from the first chunk; the standard library has no WebP.
func webpSize(b []byte) (w, h int) {
	switch string(b[12:16]) {
	case "VP8 ":
		return int(binary.LittleEndian.Uint16(b[26:])) & 0x3fff, int(binary.LittleEndian.Uint16(b[28:])) & 0x3fff
	case "VP8L":
		v := binary.LittleEndian.Uint32(b[21:])
		return int(v&0x3fff) + 1, int(v>>14&0x3fff) + 1
	case "VP8X":
		return int(uint32(b[24])|uint32(b[25])<<8|uint32(b[26])<<16) + 1, int(uint32(b[27])|uint32(b[28])<<8|uint32(b[29])<<16) + 1
	}
	return 0, 0
}

var (
	drivePath = regexp.MustCompile(`^([A-Za-z]):[\\/](.*)$`)
	sharePath = regexp.MustCompile(`(?i)^[\\/]{2}wsl(?:\.localhost|\$)[\\/][^\\/]+(.*)$`)
)

// localPath is a path as this system sees it: under WSL C:\x is /mnt/c/x, and
// \\wsl.localhost\NAME\x is /x.
func localPath(p string) string {
	if runtime.GOOS == "windows" {
		return p
	}
	if m := drivePath.FindStringSubmatch(p); m != nil {
		return "/mnt/" + strings.ToLower(m[1]) + "/" + strings.ReplaceAll(m[2], `\`, "/")
	}
	if m := sharePath.FindStringSubmatch(p); m != nil {
		return "/" + strings.TrimLeft(strings.ReplaceAll(m[1], `\`, "/"), "/")
	}
	return p
}

// readPicture reads a file an agent names.
func readPicture(what, path string, maxMB int) (Picture, []byte, error) {
	p := localPath(strings.TrimSpace(path))
	if !filepath.IsAbs(p) {
		return Picture{}, nil, fail("invalid", "%s: %q is not an absolute path", what, line(path, 200))
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return Picture{}, nil, fail("invalid", "%s: no such file: %s", what, line(path, 200))
	}
	if info.Size() > int64(maxMB)<<20 {
		return Picture{}, nil, fail("invalid", "%s: the picture is %.1f MB large; %d MB is the most (pictures.max_mb)", what, float64(info.Size())/(1<<20), maxMB)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return Picture{}, nil, fail("invalid", "%s: the file cannot be read: %s", what, line(path, 200))
	}
	pic, err := inspect(b, maxMB)
	if err != nil {
		return pic, nil, fail("invalid", "%s: %v", what, err)
	}
	return pic, b, nil
}

// windowsDir asks WSL once how Windows sees the data directory; "" elsewhere.
var windowsDir = sync.OnceValue(func() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wslpath", "-w", dataDir()).Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(string(out)), `\`)
})

func dataDir() string {
	d := os.Getenv("KOMBINAT_DATA")
	if abs, err := filepath.Abs(d); err == nil && d != "" {
		return abs
	}
	return d
}

// bothPaths is a kept file as this system and as Windows see it.
func bothPaths(p string) []string {
	out := []string{p}
	if rel, err := filepath.Rel(dataDir(), p); err == nil && windowsDir() != "" {
		out = append(out, windowsDir()+`\`+strings.ReplaceAll(rel, "/", `\`))
	}
	return out
}
