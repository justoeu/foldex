package imageopt

import (
	"encoding/binary"
	"image"
	"image/color"
)

// The estimate below is what Optimize charges the decode budget BEFORE
// image.Decode runs. It has to be an upper bound on what the request really
// allocates, so every figure is the worst case the decoder can take for the
// header it was shown — read from the decoders in the Go standard library and
// golang.org/x/image, and checked against measured allocations in
// TestEstimate_CoversMeasuredAllocation. Under-estimating is the failure that
// matters: it is exactly the bug this budget exists to close.

// estimateOverhead covers decoder and encoder working state that does not
// scale with the image: zlib/LZW windows, Huffman tables, PNG row buffers,
// the JPEG encoder's block buffers, CatmullRom's per-row weight tables.
// Measured at 2-6 MiB above the per-pixel terms across every fixture in
// TestEstimate_CoversMeasuredAllocation; 4 MiB plus the input length keeps
// every case at or under its charge with room for a toolchain's drift.
const estimateOverhead = 4 << 20

// estimateBytes returns the peak bytes Optimize may hold for an image with
// this header: the decoded frame (plus decoder-side copies), the downscale
// buffers, the destination and the encoded output.
func estimateBytes(format string, cfg image.Config, data []byte, maxDim int) int64 {
	w, h := int64(cfg.Width), int64(cfg.Height)
	total := decodeBytes(format, cfg.ColorModel, w, h, data)
	total += pipelineBytes(int(w), int(h), maxDim)
	// Some decoders (VP8 partitions) buffer the compressed stream whole.
	total += int64(len(data)) + estimateOverhead
	return total
}

// decodeBytes is what image.Decode allocates for the frame, by format and by
// the colour model DecodeConfig reported (which is the model Decode returns).
func decodeBytes(format string, model color.Model, w, h int64, data []byte) int64 {
	switch format {
	case "png":
		n := w * h * pngBytesPerPixel(pngDecodedModel(model, data))
		// Adam7: the decoder allocates the full frame first and then one image
		// per pass; the passes together are another full frame, and the GC is
		// under no obligation to reclaim them between passes.
		if pngInterlaced(data) {
			n *= 2
		}
		return n
	case "jpeg":
		// Frames are allocated in whole MCUs (up to 32×32 px with 4:1
		// sampling), so a 1-pixel-tall JPEG costs a 32-pixel-tall frame.
		pw, ph := roundUp(w, 32), roundUp(h, 32)
		var perPixel, comps int64
		switch model {
		case color.GrayModel:
			perPixel, comps = 1, 1
		case color.CMYKModel:
			// Three planes in a YCbCr, a separate black plane, then an
			// interleaved image.CMYK built from both.
			perPixel, comps = 3+1+4, 4
		case color.RGBAModel:
			// An Adobe/RGB-tagged JPEG decodes to YCbCr planes first and is
			// then copied into an image.RGBA.
			perPixel, comps = 3+4, 3
		default: // YCbCr; 4:4:4 is the largest subsampling.
			perPixel, comps = 3, 3
		}
		n := pw * ph * perPixel
		if jpegProgressive(data) {
			// Progressive scans keep every DCT coefficient as int32 until the
			// last scan: 64×4 bytes per 8×8 block = 4 bytes per pixel per
			// component at full resolution.
			n += pw * ph * 4 * comps
		}
		return n
	case "gif":
		// image.Paletted, plus a second frame-sized buffer when the frame is
		// interlaced (uninterlace copies).
		return w * h * 2
	case "webp":
		pw, ph := roundUp(w, 16), roundUp(h, 16)
		// Lossy VP8: 4:2:0 YCbCr in whole macroblocks.
		lossy := pw * ph * 2
		// Lossy + alpha, as measured: YCbCr, the alpha plane, and the alpha
		// channel decoded as a lossless NRGBA (with its transform copy) and
		// then extracted. The floor under the ALPH chunk's own charge.
		lossyAlpha := pw * ph * 12
		// The colour model is NOT the bitstream: a VP8X header reports YCbCr
		// or NYCbCrA whatever follows it, and x/image/webp accepts a VP8L
		// chunk after either. The chunks the decoder will actually reach say
		// which cost applies — and a lossless bitstream (the VP8L image, or
		// an ALPH chunk compressed with VP8L) costs what its Huffman groups
		// cost, which area does not bound (see vp8l.go).
		c := webpChunksOf(data)
		alpha := webpAlphaBytes(w, h, c)
		switch c.image {
		case "VP8L":
			return alpha + vp8lChunkBytes(w, h, c.imageBody)
		case "VP8 ":
			if model == color.NYCbCrAModel || c.hasAlpha {
				return max(lossyAlpha, lossy+alpha)
			}
			return lossy
		}
		// No image chunk the decoder can reach: it fails after the ALPH
		// chunk at most.
		return max(lossyAlpha, lossy+alpha, w*h*8)
	}
	return w * h * 8
}

// pngDecodedModel corrects the model png.DecodeConfig reports for what
// png.Decode will return. For grey and truecolour images DecodeConfig stops
// at IHDR, so it never sees a tRNS chunk — and with one, the decoder returns
// NRGBA instead of Gray/RGBA and NRGBA64 instead of Gray16/RGBA64: four times
// the bytes for a grey image, and an attacker picks the header.
func pngDecodedModel(model color.Model, data []byte) color.Model {
	switch model {
	case color.GrayModel, color.Gray16Model, color.RGBAModel, color.RGBA64Model:
	default:
		return model // paletted and alpha-carrying models are what they say
	}
	if !pngTRNSBeforeIDAT(data) {
		return model
	}
	if model == color.GrayModel || model == color.RGBAModel {
		return color.NRGBAModel
	}
	return color.NRGBA64Model
}

// pngTRNSBeforeIDAT walks the chunk headers between the signature and the
// first IDAT — the only place image/png honours tRNS — and reports whether one
// is there. Each step jumps a whole chunk by its declared length, so the walk
// costs one comparison per chunk and allocates nothing. A chunk list it cannot
// follow is answered "yes", the larger charge; image.Decode rejects such a
// file anyway.
func pngTRNSBeforeIDAT(data []byte) bool {
	const sigLen, chunkFraming = 8, 12 // length + type + CRC
	for i := sigLen; ; {
		if len(data)-i < 8 {
			return true
		}
		switch string(data[i+4 : i+8]) {
		case "tRNS":
			return true
		case "IDAT":
			return false
		}
		n := binary.BigEndian.Uint32(data[i : i+4])
		if n > 0x7fffffff || int64(n) > int64(len(data)-i-chunkFraming) {
			return true
		}
		i += chunkFraming + int(n)
	}
}

// webpChunks is what x/image/webp will reach in a RIFF WebP: the first VP8
// or VP8L chunk (the one it decodes, whatever a VP8X header before it
// promised) and the first ALPH chunk before it (decoded on arrival).
type webpChunks struct {
	image     string // "VP8 ", "VP8L", or "" when the list cannot be followed to one
	imageBody []byte
	hasAlpha  bool
	alpha     []byte
}

// webpChunksOf walks the chunk list. Like the PNG walk, it jumps whole chunks
// and allocates nothing; a chunk cut short by the end of the file yields the
// bytes that are there, which is all the decoder would read.
func webpChunksOf(data []byte) (c webpChunks) {
	const riffHeader = 12 // "RIFF", size, "WEBP"
	for i := riffHeader; len(data)-i >= 8; {
		id := string(data[i : i+4])
		n := int64(binary.LittleEndian.Uint32(data[i+4 : i+8]))
		rest := int64(len(data) - i - 8)
		body := data[i+8 : i+8+int(min(n, rest))]
		switch id {
		case "VP8 ", "VP8L":
			c.image, c.imageBody = id, body
			return c
		case "ALPH":
			if !c.hasAlpha {
				c.hasAlpha, c.alpha = true, body
			}
		}
		n += n & 1 // RIFF pads odd-sized chunks
		if n > rest {
			return c
		}
		i += 8 + int(n)
	}
	return c
}

// vp8lChunkBytes charges a VP8L image chunk: what the probe counts the decoder
// allocating, never below the area charge, and the worst case the bitstream
// allows when the probe cannot follow it.
func vp8lChunkBytes(w, h int64, body []byte) int64 {
	n, ok := vp8lBytes(body)
	if !ok {
		n = vp8lWorstBytes(w, h)
	}
	// Lossless VP8L by area: NRGBA plus a transform's full-size copy.
	return max(n, w*h*8)
}

// webpAlphaBytes charges an ALPH chunk: the w×h alpha plane, and for VP8L
// compression (method 1) the lossless decode of the plane as a w×h image.
func webpAlphaBytes(w, h int64, c webpChunks) int64 {
	if !c.hasAlpha {
		return 0
	}
	n := w * h
	if len(c.alpha) > 0 && c.alpha[0]&0x03 == 1 {
		m, ok := vp8lBodyBytes(w, h, c.alpha[1:])
		if !ok {
			m = vp8lWorstBytes(w, h)
		}
		n += m
	}
	return n
}

func pngBytesPerPixel(model color.Model) int64 {
	switch model {
	case color.GrayModel:
		return 1
	case color.Gray16Model:
		return 2
	case color.RGBAModel, color.NRGBAModel:
		return 4
	}
	if _, ok := model.(color.Palette); ok {
		return 1
	}
	// RGBA64Model / NRGBA64Model, and anything unforeseen.
	return 8
}

// pipelineBytes is what Optimize allocates after the decode for a w×h source.
func pipelineBytes(w, h, maxDim int) int64 {
	if maxDim <= 0 || (w <= maxDim && h <= maxDim) {
		// Full-size RGBA destination, plus the encoded JPEG (bytes.Buffer may
		// grow to twice its final size; a JPEG is well under 2 B/px).
		return int64(w) * int64(h) * (4 + 4)
	}
	dw, dh := scaledDims(w, h, maxDim)
	k := prescaleFactor(w, h, maxDim)
	sh := int64(h)
	var n int64
	if k > 1 {
		sw := int64(ceilDiv(w, k))
		sh = int64(ceilDiv(h, k))
		n += int64(w) * int64(k) * 4 // RGBA band
		n += sw * sh * 4             // pre-shrunk RGBA
		n += sw * 4 * 8              // per-column sums
	}
	// x/image/draw's Kernel.Scale scales X first into a [4]float64 buffer of
	// dstWidth × srcHeight — 32 bytes per entry.
	n += int64(dw) * sh * 32
	n += int64(dw) * int64(dh) * (4 + 4) // destination + encoded output
	return n
}

func roundUp(v, m int64) int64 { return (v + m - 1) / m * m }

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// pngInterlaced reads the IHDR interlace byte. image.DecodeConfig already
// validated the header, so the fixed offsets are safe; a short buffer is
// treated as interlaced, the conservative answer.
func pngInterlaced(data []byte) bool {
	const interlaceOffset = 8 + 8 + 12 // signature, chunk length+type, 12 IHDR bytes before it
	if len(data) <= interlaceOffset {
		return true
	}
	return data[interlaceOffset] != 0
}

// jpegProgressive walks the marker segments up to the first SOF and reports
// whether it is a progressive one. Anything it cannot parse is reported as
// progressive: the larger estimate is the safe one, and image.Decode will
// reject a malformed stream anyway.
func jpegProgressive(data []byte) bool {
	i := 2 // past SOI
	for i+1 < len(data) {
		if data[i] != 0xFF {
			return true
		}
		marker := data[i+1]
		i += 2
		switch {
		case marker == 0xFF: // fill byte; re-read from the second 0xFF
			i--
			continue
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8):
			continue // standalone markers carry no length
		case marker == 0xC2 || marker == 0xC6 || marker == 0xCA || marker == 0xCE:
			return true
		case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC:
			return false // a sequential SOF
		case marker == 0xDA: // SOS before any SOF: malformed
			return true
		}
		if i+1 >= len(data) {
			return true
		}
		i += int(data[i])<<8 | int(data[i+1])
	}
	return true
}
