package imageopt

import (
	"image"
	"image/draw"
)

// prescaleFactor is the integer box-filter factor applied before CatmullRom.
// x/image/draw's Kernel.Scale allocates a [4]float64 per (destination column ×
// SOURCE row) — for a 7071×7071 source going to 1024 px that is 1024×7071×32 B
// ≈ 221 MiB, more than half of what the request cost in total. Shrinking by k
// first divides that buffer by k. k keeps the pre-shrunk long side ≥ maxDim, so
// CatmullRom still does the final, non-integer step (and never upscales); the
// box average over whole k×k blocks is itself a proper anti-aliasing filter, so
// the thumbnail does not pick up moiré from the cheaper first step.
func prescaleFactor(w, h, maxDim int) int {
	long := max(w, h)
	if maxDim <= 0 || long < 2*maxDim {
		return 1
	}
	return long / maxDim
}

// boxShrink averages k×k blocks of src into a new RGBA (premultiplied, so
// transparent pixels do not darken their neighbours). It converts one band of
// k source rows at a time through draw.Draw — which reads any decoded type
// via RGBA64At without per-pixel allocation — so the only full-size buffer
// alive is the decoded source itself.
func boxShrink(src image.Image, k int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	ow, oh := ceilDiv(w, k), ceilDiv(h, k)
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	band := image.NewRGBA(image.Rect(0, 0, w, k))
	sums := make([]uint64, ow*4)
	for oy := 0; oy < oh; oy++ {
		y0 := b.Min.Y + oy*k
		rows := min(k, b.Max.Y-y0)
		draw.Draw(band, image.Rect(0, 0, w, rows), src, image.Pt(b.Min.X, y0), draw.Src)
		clear(sums)
		for r := 0; r < rows; r++ {
			row := band.Pix[r*band.Stride : r*band.Stride+4*w]
			for x := 0; x < w; x++ {
				s := sums[4*(x/k) : 4*(x/k)+4 : 4*(x/k)+4]
				p := row[4*x : 4*x+4 : 4*x+4]
				s[0] += uint64(p[0])
				s[1] += uint64(p[1])
				s[2] += uint64(p[2])
				s[3] += uint64(p[3])
			}
		}
		dst := out.Pix[oy*out.Stride : oy*out.Stride+4*ow]
		for ox := 0; ox < ow; ox++ {
			n := uint64(min(k, w-ox*k) * rows)
			for c := 0; c < 4; c++ {
				dst[4*ox+c] = uint8((sums[4*ox+c] + n/2) / n)
			}
		}
	}
	return out
}
