package rv

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func picture(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// home starts a run of its own with an empty store and answers a directory for pictures.
func home(t *testing.T) string {
	t.Helper()
	t.Chdir("../../..") // the core runs a module in its own directory, where the texts are
	t.Setenv("KOMBINAT_DATA", t.TempDir())
	t.Setenv("KOMBINAT_ACTOR", "web")
	t.Setenv("KOMBINAT_CONFIG", "")
	t.Setenv("KOMBINAT_EVENTS", "")
	return t.TempDir()
}

func ask(t *testing.T, want string, req map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(req)
	var out bytes.Buffer
	API(bytes.NewReader(raw), &out)
	var doc struct {
		OK    bool
		Data  map[string]any
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%s: %v", out.String(), err)
	}
	if doc.Error.Code != want {
		t.Fatalf("%v: got %q (%s), want %q", req["op"], doc.Error.Code, doc.Error.Message, want)
	}
	return doc.Data
}

func item(t *testing.T, d map[string]any) map[string]any {
	t.Helper()
	x, ok := d["item"].(map[string]any)
	if !ok {
		t.Fatalf("no item in %v", d)
	}
	return x
}

func work(t *testing.T, dir string) {
	t.Helper()
	for _, n := range []string{"a.png", "b.png"} {
		if err := os.WriteFile(filepath.Join(dir, n), picture(t, 400, 200), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ask(t, "", map[string]any{"op": "submit", "project": "cabin", "title": "Light", "before": filepath.Join(dir, "a.png"), "after": filepath.Join(dir, "b.png")})
}

func TestMarks(t *testing.T) {
	dir := home(t)
	work(t, dir)
	mark := func(want string, m map[string]any) map[string]any {
		t.Helper()
		req := map[string]any{"op": "mark", "id": 1, "picture": "after"}
		for k, v := range m {
			req[k] = v
		}
		return ask(t, want, req)
	}
	mark("", map[string]any{"x": 0.5, "y": 0.25, "text": "too dark"})
	mark("", map[string]any{"x": 0.25, "y": 0.5, "w": 0.5, "h": 0.5})
	mark("invalid", map[string]any{"x": 1.2, "y": 0.5})
	mark("invalid", map[string]any{"x": 0.9, "y": 0.5, "w": 0.4, "h": 0.1})
	mark("invalid", map[string]any{"x": 0.5, "y": 0.5, "picture": "other"})
	mark("invalid", map[string]any{"x": 0.5, "y": 0.5, "refs": []string{"../../secret.png"}})
	ask(t, "invalid", map[string]any{"op": "decide", "id": 1, "decision": "fix"}) // the second has no remark
	// kept: another run sees them
	if x := item(t, ask(t, "", map[string]any{"op": "show", "id": 1})); len(x["marks"].([]any)) != 2 {
		t.Fatalf("marks: %v", x["marks"])
	}
	// an agent may not touch them, nor overwrite them with a new version
	t.Setenv("KOMBINAT_ACTOR", "worker")
	mark("forbidden", map[string]any{"x": 0.5, "y": 0.5})
	for _, op := range []string{"unmark", "decide", "undo", "draft", "tick", "sent", "upload"} {
		ask(t, "forbidden", map[string]any{"op": op, "id": 1, "n": 1})
	}
	ask(t, "conflict", map[string]any{"op": "submit", "project": "cabin", "title": "Light", "replaces": 1})
	t.Setenv("KOMBINAT_ACTOR", "web")
	// numbers close up
	x := item(t, ask(t, "", map[string]any{"op": "unmark", "id": 1, "n": 1}))
	if m := x["marks"].([]any); len(m) != 1 || m[0].(map[string]any)["n"].(float64) != 1 {
		t.Fatalf("after unmark: %v", m)
	}
	mark("", map[string]any{"n": 1, "x": 0.25, "y": 0.5, "w": 0.5, "h": 0.5, "text": "sofa"})
	got := ask(t, "", map[string]any{"op": "decide", "id": 1, "decision": "fix", "note": "nearly"})
	req := got["request"].(string)
	for _, s := range []string{"nearly", "sofa", "x 100, y 100, 200 × 100 px", "marked-after-1.png", `"replaces": 1`} {
		if !strings.Contains(req, s) {
			t.Errorf("no %q in the request:\n%s", s, req)
		}
	}
	// a new version: the remarks become earlier ones, to be ticked off
	x = item(t, ask(t, "", map[string]any{"op": "submit", "project": "cabin", "title": "Light", "after": filepath.Join(dir, "b.png"), "replaces": 1}))
	if x["round"].(float64) != 2 || x["state"] != "open" || len(x["past"].([]any)) != 1 {
		t.Fatalf("second round: %v", x)
	}
	ask(t, "", map[string]any{"op": "tick", "id": 1, "n": 1, "done": true})
	x = item(t, ask(t, "", map[string]any{"op": "show", "id": 1}))
	if m := x["past"].([]any)[0].(map[string]any)["marks"].([]any)[0].(map[string]any); m["done"] != true {
		t.Fatalf("tick: %v", m)
	}
}

func TestDecisions(t *testing.T) {
	dir := home(t)
	work(t, dir)
	if d := ask(t, "", map[string]any{"op": "submit", "project": "cabin", "title": "Light"}); d["duplicate"] != true {
		t.Fatalf("a second item: %v", d)
	}
	ask(t, "", map[string]any{"op": "decide", "id": 1, "decision": "later"})
	name := filepath.Join(os.Getenv("KOMBINAT_DATA"), "items", "1.json")
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var kept map[string]any
	_ = json.Unmarshal(raw, &kept)
	if kept["state"] != "later" {
		t.Fatalf("not put off: %v", kept)
	}
	kept["later_until"] = "2020-01-01T00:00:00Z"
	raw, _ = json.Marshal(kept)
	if err := os.WriteFile(name, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if d := ask(t, "", map[string]any{"op": "counts"}); d["cabin"].(float64) != 1 {
		t.Fatalf("it did not come back: %v", d)
	}
	ask(t, "", map[string]any{"op": "decide", "id": 1, "decision": "accept"})
	ask(t, "conflict", map[string]any{"op": "decide", "id": 1, "decision": "fix", "note": "no"})
	if x := item(t, ask(t, "", map[string]any{"op": "undo", "id": 1})); x["state"] != "open" {
		t.Fatalf("undo: %v", x["state"])
	}
	ask(t, "invalid", map[string]any{"op": "decide", "id": 1, "decision": "answer", "answer": "yes"}) // a work has no answer
	ask(t, "invalid", map[string]any{"op": "submit", "title": "x", "surprise": 1})
}

func TestPictures(t *testing.T) {
	dir := home(t)
	work(t, dir)
	bad := filepath.Join(dir, "bad.png")
	if err := os.WriteFile(bad, []byte("GIF89a no picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	ask(t, "invalid", map[string]any{"op": "submit", "title": "bad", "after": bad})
	ask(t, "invalid", map[string]any{"op": "submit", "title": "bad", "after": "relative.png"})
	big := append(picture(t, 10, 10), make([]byte, 13<<20)...)
	if err := os.WriteFile(bad, big, 0o600); err != nil {
		t.Fatal(err)
	}
	ask(t, "invalid", map[string]any{"op": "submit", "title": "big", "after": bad})
	up := func(want string, b []byte, size int) map[string]any {
		t.Helper()
		return ask(t, want, map[string]any{"op": "upload", "id": 1, "size": size, "offset": 0, "data": base64.StdEncoding.EncodeToString(b)})
	}
	up("invalid", []byte("GIF89a no picture at all"), 24)
	up("invalid", picture(t, 10, 10), 13<<20)
	p := picture(t, 30, 20)
	first := up("", p[:20], len(p))
	last := ask(t, "", map[string]any{"op": "upload", "id": 1, "size": len(p), "offset": 20, "upload": first["upload"], "data": base64.StdEncoding.EncodeToString(p[20:])})
	file := last["ref"].(map[string]any)["file"].(string)
	ask(t, "", map[string]any{"op": "mark", "id": 1, "picture": "before", "x": 0, "y": 0, "refs": []string{file}})
	got := ask(t, "", map[string]any{"op": "image", "id": 1, "which": file})
	if b, _ := base64.StdEncoding.DecodeString(got["data"].(string)); !bytes.Equal(b, p) || got["type"] != "image/png" {
		t.Fatalf("the reference came back changed")
	}
	ask(t, "invalid", map[string]any{"op": "image", "id": 1, "which": "../1.json"})
	_ = filepath.WalkDir(os.Getenv("KOMBINAT_DATA"), func(p string, e os.DirEntry, _ error) error {
		if i, err := e.Info(); err == nil && !e.IsDir() && i.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", p, i.Mode())
		}
		return nil
	})
}

func TestWebp(t *testing.T) {
	b := []byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00\x7f\x07\x00\x37\x04\x00")
	if w, h := webpSize(b); w != 1920 || h != 1080 {
		t.Fatalf("%d × %d", w, h)
	}
	if _, err := inspect(b, 12); err != nil {
		t.Fatal(err)
	}
	if _, err := marked(b, []Mark{{N: 1, Picture: "after"}}); err == nil {
		t.Fatal("a WebP cannot be drawn on")
	}
}

func TestDrawing(t *testing.T) {
	raw := picture(t, 800, 400)
	out, err := marked(raw, []Mark{{N: 1, X: .5, Y: .5}, {N: 12, X: .1, Y: .1, W: .2, H: .5}, {N: 3, X: 1, Y: 0}})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds() != image.Rect(0, 0, 800, 400) {
		t.Fatal(err, img.Bounds())
	}
	if c := color.GrayModel.Convert(img.At(400, 200)).(color.Gray); c.Y < 128 {
		t.Errorf("no mark at the point: %v", c)
	}
	if c := color.GrayModel.Convert(img.At(160, 140)).(color.Gray); c.Y != 0 {
		t.Errorf("the inside of a frame is covered: %v", c)
	}
}

func TestLongRequest(t *testing.T) {
	dir := home(t)
	work(t, dir)
	for i := range 12 {
		ask(t, "", map[string]any{"op": "mark", "id": 1, "picture": "after", "x": .1, "y": .1, "text": fmt.Sprint(i, strings.Repeat(" long", 300))})
	}
	req := ask(t, "", map[string]any{"op": "decide", "id": 1, "decision": "fix"})["request"].(string)
	if len(req) > 11000 || !strings.Contains(req, "1-request.txt") {
		t.Fatalf("%d bytes: %.300s", len(req), req)
	}
}
