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
