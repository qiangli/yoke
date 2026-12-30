// Command todaymark draws the shared Today calendar and its two location
// badges on a 16-unit grid. Both exports are opaque for phone launchers.
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

// sizes pairs each exported pixel size with whether it is drawn as a
// maskable icon (content kept inside the ~80% launcher safe zone, with the
// badge's own background colour filling the rest, per the web app manifest
// icon "purpose" convention). 192 and 512 are the PWA manifest minimums.
var sizes = []struct {
	px       int
	maskable bool
}{
	{16, false},
	{180, false},
	{192, false},
	{512, false},
	{512, true},
}

func main() {
	for _, badge := range []string{"house", "cloud"} {
		for _, s := range sizes {
			name := fmt.Sprintf("today-%s-%d.png", badge, s.px)
			if s.maskable {
				name = fmt.Sprintf("today-%s-%d-maskable.png", badge, s.px)
			}
			f, err := os.Create(filepath.Join("assets", name))
			if err != nil {
				panic(err)
			}
			if err := png.Encode(f, draw(s.px, badge, s.maskable)); err != nil {
				panic(err)
			}
			if err := f.Close(); err != nil {
				panic(err)
			}
		}
	}
}

// Sample the same contours at each size so the tab keeps a crisp roof
// and a distinct door even after antialiasing. A maskable export samples a
// wider window of the same coordinate space, centered on the badge, so the
// glyph shrinks toward the middle while the background still reaches every
// edge — safe under a launcher's circular or squircle crop.
func draw(size int, badge string, maskable bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	const samples = 8
	const area = samples * samples
	const safeFraction = 0.8 // fraction of the canvas the glyph occupies when maskable
	window := 16.0
	if maskable {
		window = 16.0 / safeFraction
	}
	step := window / float64(samples*size)
	offset := (window - 16.0) / 2
	for y := range size {
		for x := range size {
			var r, g, b int
			for sy := range samples {
				for sx := range samples {
					cx := (float64(x*samples+sx)+0.5)*step - offset
					cy := (float64(y*samples+sy)+0.5)*step - offset
					c := ink(cx, cy, badge)
					r += int(c.R)
					g += int(c.G)
					b += int(c.B)
				}
			}
			img.SetRGBA(x, y, color.RGBA{uint8(r / area), uint8(g / area), uint8(b / area), 255})
		}
	}
	return img
}

func ink(x, y float64, badge string) color.RGBA {
	violet := color.RGBA{0x61, 0x41, 0xe8, 255}
	indigo := color.RGBA{0x27, 0x1e, 0x68, 255}
	white := color.RGBA{255, 255, 255, 255}
	roundRect := func(left, top, right, bottom, r float64) bool {
		dx := max(left+r-x, 0, x-right+r)
		dy := max(top+r-y, 0, y-bottom+r)
		return dx*dx+dy*dy <= r*r
	}
	if roundRect(4, 1, 6, 4, 0.65) || roundRect(10, 1, 12, 4, 0.65) {
		return white
	}
	if !roundRect(1, 2, 15, 15, 2) || y >= 5 && y < 6 {
		return violet
	}
	if roundRect(3, 8, 5, 10, 0.4) || roundRect(3, 11, 5, 13, 0.4) {
		return violet
	}
	if badge == "cloud" {
		if roundRect(6, 10, 14, 13.5, 1.75) || math.Hypot(x-10, y-10) < 2.5 {
			return indigo
		}
	} else {
		roof := math.Abs(x-10) <= y-6.5 && y < 10.5
		walls := x >= 7 && x <= 13 && y >= 10 && y <= 14
		door := x >= 9 && x <= 11 && y >= 11
		if (roof || walls) && !door {
			return indigo
		}
	}
	return white
}
