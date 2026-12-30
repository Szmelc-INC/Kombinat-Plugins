package rv

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strconv"
)

// The colours of the marks on the page in its warm theme; both together show on any picture.
var (
	light = color.RGBA{0xe6, 0xd9, 0xc6, 0xff}
	dark  = color.RGBA{0x15, 0x13, 0x0f, 0xff}
)

// digits are 3 × 5 cells each, row by row, so that no font is needed.
var digits = [10]string{"###" + "#.#" + "#.#" + "#.#" + "###", ".#." + "##." + ".#." + ".#." + "###", "###" + "..#" + "###" + "#.." + "###",
	"###" + "..#" + "###" + "..#" + "###", "#.#" + "#.#" + "###" + "..#" + "..#", "###" + "#.." + "###" + "..#" + "###", "###" + "#.." + "###" + "#.#" + "###",
	"###" + "..#" + "..#" + "..#" + "..#", "###" + "#.#" + "###" + "#.#" + "###", "###" + "#.#" + "###" + "..#" + "###"}

// spot is a mark in pixels of a picture of w × h.
func (m Mark) spot(w, h int) image.Rectangle {
	px := func(v float64, n int) int { return int(math.Round(v * float64(n))) }
	return image.Rect(px(m.X, w), px(m.Y, h), px(m.X+m.W, w), px(m.Y+m.H, h))
}

// marked draws the numbers and frames of the marks on a copy of a picture, as PNG.
func marked(raw []byte, marks []Mark) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), src, b.Min, draw.Src)
	fill := func(r image.Rectangle, c color.RGBA) {
		draw.Draw(img, r, &image.Uniform{C: c}, image.Point{}, draw.Src)
	}
	size := max(24, min(w, h)/24)
	thin := max(1, size/16)
	ring := func(r image.Rectangle, c color.RGBA) {
		in := r.Inset(thin)
		if in.Empty() {
			return
		}
		fill(image.Rect(r.Min.X, r.Min.Y, r.Max.X, in.Min.Y), c)
		fill(image.Rect(r.Min.X, in.Max.Y, r.Max.X, r.Max.Y), c)
		fill(image.Rect(r.Min.X, in.Min.Y, in.Min.X, in.Max.Y), c)
		fill(image.Rect(in.Max.X, in.Min.Y, r.Max.X, in.Max.Y), c)
	}
	for _, m := range marks {
		r := m.spot(w, h)
		if m.W > 0 && m.H > 0 {
			ring(r.Inset(-thin), dark)
			ring(r, light)
			ring(r.Inset(thin), dark)
		} else {
			dot := image.Rectangle{r.Min, r.Min}
			fill(dot.Inset(-3*thin), dark)
			fill(dot.Inset(-2*thin), light)
		}
		// The badge stands beside the point; at an edge it turns to the other side, as on the page.
		n := strconv.Itoa(m.N)
		cell := max(2, size/9)
		wide := max(size, (4*len(n)-1)*cell+4*cell)
		step := 0
		if m.W == 0 || m.H == 0 {
			step = 5 * thin
		}
		at := image.Pt(r.Min.X+step, r.Min.Y-size-step)
		if at.Y < 0 {
			at.Y = r.Min.Y + step
		}
		if at.X+wide > w {
			at.X = r.Min.X - wide - step
		}
		badge := image.Rectangle{at, at.Add(image.Pt(wide, size))}
		fill(badge, dark)
		fill(badge.Inset(thin), light)
		x := at.X + (wide-(4*len(n)-1)*cell)/2
		y := at.Y + (size-5*cell)/2
		for _, d := range n {
			for i, on := range digits[d-'0'] {
				if on == '#' {
					fill(image.Rect(x+i%3*cell, y+i/3*cell, x+(i%3+1)*cell, y+(i/3+1)*cell), dark)
				}
			}
			x += 4 * cell
		}
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	err = enc.Encode(&out, img)
	return out.Bytes(), err
}
