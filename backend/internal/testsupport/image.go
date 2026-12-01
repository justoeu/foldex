// Package testsupport holds test fixtures shared across packages: decode-bomb
// images and production-source AST walkers. It exists so a fix to a fixture
// (e.g. a decoder quirk in the image library, or skipping generated files in
// the walker) cannot silently miss the other packages that need it.
//
// Test-only: production code must not import this package.
package testsupport

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math/bits"
	"testing"

	"github.com/stretchr/testify/require"
)

// PNG encodes a solid-color w×h PNG.
func PNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// BombPNG is a tiny PNG whose IHDR declares 8000×8000 (64 MP, over the 50 MP
// decode cap) while the IDAT stays a 1×1 pixel. Decoding it naively would let
// any decoder OOM; the decode-cap guards must refuse before image.Decode
// allocates.
func BombPNG(t *testing.T) []byte {
	t.Helper()
	bomb := append([]byte(nil), PNG(t, 1, 1)...)
	require.GreaterOrEqual(t, len(bomb), 33)
	binary.BigEndian.PutUint32(bomb[16:20], 8_000)
	binary.BigEndian.PutUint32(bomb[20:24], 8_000)
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29]))
	return bomb
}

// PNG colour types, as written in IHDR.
const (
	PNGGray      byte = 0
	PNGRGB       byte = 2
	PNGPaletted  byte = 3
	PNGGrayAlpha byte = 4
	PNGRGBA      byte = 6
)

// StreamPNG writes a VALID w×h PNG of the given colour type and bit depth
// (8 or 16; paletted is 8) without ever holding the decoded frame: the rows
// are generated and deflated one at a time, and every row after the first is
// filter "Up" with zero deltas, so a 7071×7071 16-bit image comes out around a
// megabyte. That is the shape a memory-amplification attack takes — a small
// file whose decode is fully legitimate and enormous — and, unlike BombPNG,
// image.Decode really does decode it, so a test can measure what admitting it
// costs. interlaced writes the Adam7 pass layout.
func StreamPNG(t testing.TB, w, h int, colorType, bitDepth byte, interlaced bool) []byte {
	t.Helper()
	return streamPNG(t, w, h, colorType, bitDepth, interlaced, false)
}

// StreamPNGTransparent is StreamPNG with a tRNS chunk before the IDAT. For a
// grey or truecolour image that one chunk changes what image/png decodes to —
// NRGBA or NRGBA64 instead of Gray, Gray16, RGBA or RGBA64 — while
// png.DecodeConfig, which stops reading at IHDR for these colour types, still
// reports the opaque model. Only grey and truecolour take this chunk shape.
func StreamPNGTransparent(t testing.TB, w, h int, colorType, bitDepth byte, interlaced bool) []byte {
	t.Helper()
	require.Contains(t, []byte{PNGGray, PNGRGB}, colorType, "tRNS fixtures are grey or truecolour")
	return streamPNG(t, w, h, colorType, bitDepth, interlaced, true)
}

func streamPNG(t testing.TB, w, h int, colorType, bitDepth byte, interlaced, trns bool) []byte {
	t.Helper()
	channels := map[byte]int{PNGGray: 1, PNGRGB: 3, PNGPaletted: 1, PNGGrayAlpha: 2, PNGRGBA: 4}[colorType]
	require.NotZero(t, channels, "unknown PNG colour type %d", colorType)
	bpp := channels * int(bitDepth) / 8
	require.Positive(t, bpp)

	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
	ihdr[8], ihdr[9] = bitDepth, colorType
	if interlaced {
		ihdr[12] = 1
	}
	writePNGChunk(&out, "IHDR", ihdr)
	if colorType == PNGPaletted {
		writePNGChunk(&out, "PLTE", []byte{200, 80, 120})
	}
	if trns {
		// One transparent sample value: 2 bytes per channel, whatever the depth.
		writePNGChunk(&out, "tRNS", make([]byte, 2*channels))
	}

	var idat bytes.Buffer
	zw, err := zlib.NewWriterLevel(&idat, zlib.BestSpeed)
	require.NoError(t, err)
	writePass := func(pw, ph int) {
		if pw == 0 || ph == 0 {
			return
		}
		first := make([]byte, 1+pw*bpp)
		if colorType != PNGPaletted { // index 0 is the only palette entry
			for i := 1; i < len(first); i++ {
				first[i] = byte(i * 37)
			}
		}
		_, err := zw.Write(first)
		require.NoError(t, err)
		up := make([]byte, 1+pw*bpp)
		up[0] = 2 // filter Up: every row repeats the one above
		for y := 1; y < ph; y++ {
			_, err := zw.Write(up)
			require.NoError(t, err)
		}
	}
	if interlaced {
		for _, p := range [7][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
			writePass((w-p[0]+p[2]-1)/p[2], (h-p[1]+p[3]-1)/p[3])
		}
	} else {
		writePass(w, h)
	}
	require.NoError(t, zw.Close())
	writePNGChunk(&out, "IDAT", idat.Bytes())
	writePNGChunk(&out, "IEND", nil)
	return out.Bytes()
}

func writePNGChunk(buf *bytes.Buffer, typ string, data []byte) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(data)))
	buf.Write(n[:])
	crc := crc32.NewIEEE()
	buf.WriteString(typ)
	_, _ = crc.Write([]byte(typ))
	buf.Write(data)
	_, _ = crc.Write(data)
	binary.BigEndian.PutUint32(n[:], crc.Sum32())
	buf.Write(n[:])
}

// StreamWebPLossless writes a VALID w×h lossless WebP (a VP8L bitstream) of a
// single colour, in a couple of dozen bytes: every Huffman code is a
// one-symbol "simple" code, so each pixel costs zero bits and the decoder
// still allocates and fills the whole frame. vp8x wraps the bitstream in the
// extended container (a VP8X chunk without the alpha flag), whose header
// webp.DecodeConfig reports as YCbCr — a lossy model — although the decoder
// then accepts the VP8L chunk that follows and decodes it as NRGBA.
// paletteColors > 0 adds a colour-indexing transform with that many entries
// (≤ 16 packs several pixels per byte, which the decoder expands into a
// second full-size buffer).
func StreamWebPLossless(t testing.TB, w, h int, vp8x bool, paletteColors int) []byte {
	t.Helper()
	require.True(t, w >= 1 && w <= 1<<14 && h >= 1 && h <= 1<<14, "VP8L sides are 1..16384")
	require.True(t, paletteColors >= 0 && paletteColors <= 256)

	var bw lsbWriter
	bw.write(0x2f, 8) // VP8L signature
	bw.write(uint32(w-1), 14)
	bw.write(uint32(h-1), 14)
	bw.write(0, 1) // alpha_is_used
	bw.write(0, 3) // version
	// Five one-symbol Huffman codes (green, red, blue, alpha, distance): the
	// pixel is opaque black, the palette entries all the same.
	simpleCodes := func(alpha uint32) {
		for _, sym := range []uint32{0, 0, 0, alpha, 0} {
			bw.write(1, 1) // simple code
			bw.write(0, 1) // one symbol
			bw.write(1, 1) // 8-bit symbol
			bw.write(sym, 8)
		}
	}
	if paletteColors > 0 {
		bw.write(1, 1) // a transform follows
		bw.write(3, 2) // colour indexing
		bw.write(uint32(paletteColors-1), 8)
		bw.write(0, 1)   // palette sub-image: no colour cache
		simpleCodes(255) // the entries' colour is irrelevant: only the index is decoded per pixel
	}
	bw.write(0, 1) // no more transforms
	bw.write(0, 1) // no colour cache
	bw.write(0, 1) // no meta Huffman image
	simpleCodes(255)
	vp8l := bw.bytes()

	var body bytes.Buffer
	body.WriteString("WEBP")
	if vp8x {
		x := make([]byte, 10)
		putUint24LE(x[4:7], uint32(w-1))
		putUint24LE(x[7:10], uint32(h-1))
		writeRIFFChunk(&body, "VP8X", x)
	}
	writeRIFFChunk(&body, "VP8L", vp8l)
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

// StreamWebPLosslessGroups writes a VALID w×h lossless WebP whose meta prefix
// ("entropy") image declares `groups` Huffman groups — the structure x/image's
// vp8l decoder allocates per group and an area-based charge does not see. It
// is the adversarial shape: every group carries the largest trees a few bytes
// can describe (a 2^k-symbol code of uniform length k is ~8 bytes of stream
// and up to 32 KiB of decoder nodes), and cacheBits (0, or 1..11) widens the
// green alphabet by a colour cache, as a real encoder may. Tiles map to groups
// round-robin and the last tile always names groups-1, so with fewer 4×4
// tiles than groups the decoder still parses every group but keeps only the
// referenced ones (its remap path). groups is 1..2600; 2600 is x/image's cap.
// Deterministic: the same arguments always give the same bytes.
func StreamWebPLosslessGroups(t testing.TB, w, h, groups, cacheBits int, vp8x bool) []byte {
	t.Helper()
	require.True(t, w >= 1 && w <= 1<<14 && h >= 1 && h <= 1<<14, "VP8L sides are 1..16384")
	var bw lsbWriter
	bw.write(0x2f, 8) // VP8L signature
	bw.write(uint32(w-1), 14)
	bw.write(uint32(h-1), 14)
	bw.write(0, 1) // alpha_is_used
	bw.write(0, 3) // version
	writeVP8LGroupsBody(t, &bw, w, h, groups, cacheBits)
	return webpFile(w, h, vp8x, false, chunk{"VP8L", bw.bytes()})
}

// StreamWebPAlphaGroups writes the same many-groups bitstream as the ALPH
// chunk of an extended (VP8X, alpha flag set) WebP: x/image/webp decodes an
// ALPH chunk compressed with method 1 as a w×h VP8L image as soon as it meets
// it — before, and whatever, the image chunk. The file carries no image
// chunk, so the decode fails, but only after the alpha plane was decoded.
func StreamWebPAlphaGroups(t testing.TB, w, h, groups, cacheBits int) []byte {
	t.Helper()
	require.True(t, w >= 1 && w <= 1<<14 && h >= 1 && h <= 1<<14, "ALPH planes are 1..16384 a side")
	var bw lsbWriter
	bw.write(1, 8) // ALPH header: no pre-processing, no filter, method 1 (VP8L)
	writeVP8LGroupsBody(t, &bw, w, h, groups, cacheBits)
	return webpFile(w, h, true, true, chunk{"ALPH", bw.bytes()})
}

// writeVP8LGroupsBody writes a VP8L bitstream after its 5-byte header.
func writeVP8LGroupsBody(t testing.TB, bw *lsbWriter, w, h, groups, cacheBits int) {
	t.Helper()
	require.True(t, groups >= 1 && groups <= 2600, "x/image accepts 1..2600 groups")
	require.True(t, cacheBits >= 0 && cacheBits <= 11)
	bw.write(0, 1) // no transform
	if cacheBits > 0 {
		bw.write(1, 1)
		bw.write(uint32(cacheBits), 4)
	} else {
		bw.write(0, 1)
	}
	if groups > 1 {
		bw.write(1, 1) // meta prefix image follows
		bw.write(0, 3) // 4×4 tiles
		tiles := ((w + 3) / 4) * ((h + 3) / 4)
		// Entropy sub-image: no colour cache; green carries the index's low
		// byte (256 codes of 8 bits), red its high nibble (16 codes of 4
		// bits), the other three are one-symbol codes that cost no bits.
		bw.write(0, 1)
		writeUniformCode(bw, 8)
		writeUniformCode(bw, 4)
		writeUniformCode(bw, 0)
		writeUniformCode(bw, 0)
		writeUniformCode(bw, 0)
		for i := range tiles {
			g := i % groups
			if i == tiles-1 {
				g = groups - 1
			}
			writeUniformSymbol(bw, uint32(g&0xff), 8)
			writeUniformSymbol(bw, uint32(g>>8), 4)
		}
	} else {
		bw.write(0, 1)
	}
	green := uint(8) // 280 symbols without a cache: 256 codes of 8 bits
	if cacheBits > 0 {
		green = uint(bits.Len(uint(280+1<<cacheBits))) - 1
	}
	for range groups {
		writeUniformCode(bw, green)
		writeUniformCode(bw, 8) // red
		writeUniformCode(bw, 8) // blue
		writeUniformCode(bw, 8) // alpha
		writeUniformCode(bw, 5) // distance: 32 of its 40 codes
	}
	// Pixels: every one an opaque-black literal, whatever group its tile uses
	// (all groups share the same code shapes).
	for range w * h {
		writeUniformSymbol(bw, 0, green)
		writeUniformSymbol(bw, 0, 8)
		writeUniformSymbol(bw, 0, 8)
		writeUniformSymbol(bw, 255, 8)
	}
}

// writeUniformCode writes a normal Huffman code giving symbols 0..2^k-1 a
// code of length k (a complete code), or for k == 0 a one-symbol simple code
// for symbol 0. The code-length code has a single symbol (k), so the 2^k
// lengths cost no bits at all: the stream pays only for the header.
func writeUniformCode(bw *lsbWriter, k uint) {
	if k == 0 {
		bw.write(1, 1) // simple
		bw.write(0, 1) // one symbol
		bw.write(0, 1) // 1-bit symbol
		bw.write(0, 1)
		return
	}
	order := []uint{17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	pos := 0
	for order[pos] != k {
		pos++
	}
	nCodes := max(4, pos+1)
	bw.write(0, 1) // normal code
	bw.write(uint32(nCodes-4), 4)
	for i := range nCodes {
		if order[i] == k {
			bw.write(1, 3)
		} else {
			bw.write(0, 3)
		}
	}
	ms := uint32(1)<<k - 2 // max_symbol = ms + 2 lengths are read
	n := uint(0)           // its width is 2 + 2n bits
	for 2+2*n < uint(bits.Len32(ms)) {
		n++
	}
	bw.write(1, 1)
	bw.write(uint32(n), 3)
	bw.write(ms, 2+2*n)
}

// writeUniformSymbol writes symbol s of a uniform length-k code: canonical
// codes of equal length are the symbols themselves, sent MSB first.
func writeUniformSymbol(bw *lsbWriter, s uint32, k uint) {
	for i := int(k) - 1; i >= 0; i-- {
		bw.write(s>>uint(i)&1, 1)
	}
}

type chunk struct {
	id   string
	data []byte
}

// webpFile wraps chunks in a RIFF WebP, behind a VP8X header when vp8x.
func webpFile(w, h int, vp8x, alpha bool, chunks ...chunk) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	if vp8x {
		x := make([]byte, 10)
		if alpha {
			x[0] = 1 << 4
		}
		putUint24LE(x[4:7], uint32(w-1))
		putUint24LE(x[7:10], uint32(h-1))
		writeRIFFChunk(&body, "VP8X", x)
	}
	for _, c := range chunks {
		writeRIFFChunk(&body, c.id, c.data)
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

type lsbWriter struct {
	buf   []byte
	acc   uint64
	nBits uint
}

func (b *lsbWriter) write(v uint32, n uint) {
	b.acc |= uint64(v&(1<<n-1)) << b.nBits
	b.nBits += n
	for b.nBits >= 8 {
		b.buf = append(b.buf, byte(b.acc))
		b.acc >>= 8
		b.nBits -= 8
	}
}

func (b *lsbWriter) bytes() []byte {
	if b.nBits > 0 {
		return append(b.buf, byte(b.acc))
	}
	return b.buf
}

func putUint24LE(b []byte, v uint32) { b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16) }

func writeRIFFChunk(buf *bytes.Buffer, id string, data []byte) {
	buf.WriteString(id)
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)
	if len(data)%2 == 1 {
		buf.WriteByte(0)
	}
}
