package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
)

// appIconPNG draws Courier's icon (a blue rounded square with two arrows)
// at the given size. Generated in code so there are no asset files to ship.
func appIconPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	blue := color.NRGBA{0x5b, 0x9d, 0xff, 0xff}
	white := color.NRGBA{0xff, 0xff, 0xff, 0xff}
	s := float64(size)
	radius := s * 0.22
	inRounded := func(x, y float64) bool {
		cx := math.Max(radius, math.Min(s-radius, x))
		cy := math.Max(radius, math.Min(s-radius, y))
		dx, dy := x-cx, y-cy
		return dx*dx+dy*dy <= radius*radius
	}
	// Two arrows: top one pointing right, bottom one pointing left.
	inArrow := func(x, y, rowY float64, right bool) bool {
		th := s * 0.07
		left, rightEnd := s*0.22, s*0.78
		head := s * 0.17
		if !right {
			x = s - x // mirror
		}
		if x >= left && x <= rightEnd-head*0.6 && math.Abs(y-rowY) <= th {
			return true
		}
		// triangle head
		dx := rightEnd - x
		if dx >= 0 && dx <= head && math.Abs(y-rowY) <= dx*0.85 {
			return true
		}
		return false
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			if !inRounded(fx, fy) {
				continue
			}
			c := blue
			if inArrow(fx, fy, s*0.36, true) || inArrow(fx, fy, s*0.64, false) {
				c = white
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}

var faviconOnce = sync.OnceValue(func() []byte { return appIconPNG(64) })
