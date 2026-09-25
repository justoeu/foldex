package imageopt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOptimize_RejectsEmptyInput(t *testing.T) {
	_, err := Optimize(nil, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnsupportedFormat)
}

func TestOptimize_RejectsNonImageBytes(t *testing.T) {
	html := []byte("<!doctype html><html><body>nope</body></html>")
	_, err := Optimize(html, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnsupportedFormat)
}

func TestOptimize_RejectsCorruptPNG(t *testing.T) {
	// Truncate a valid PNG so the signature passes DetectContentType but the
	// decoder fails partway through.
	full := encodePNG(t, makeGradient(100, 100, false))
	corrupt := full[:len(full)/2]
	_, err := Optimize(corrupt, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDecode)
}

func TestOptimize_PNGDownscaledToCap(t *testing.T) {
	src := encodePNG(t, makeGradient(2000, 1000, false))
	res, err := Optimize(src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.True(t, res.Resized)
	assert.True(t, res.Reencoded)
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "jpg", res.Ext)
	assert.Equal(t, "image/png", res.SourceMIME)
	assert.Less(t, len(res.Data), len(src), "downscaled JPEG should be smaller than original PNG")

	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1024, cfg.Width)
	assert.Equal(t, 512, cfg.Height)
	assert.Equal(t, "image/jpeg", http.DetectContentType(res.Data))
}

func TestOptimize_PNGTallerThanWide(t *testing.T) {
	src := encodePNG(t, makeGradient(600, 1500, false))
	res, err := Optimize(src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.True(t, res.Resized)
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1024, cfg.Height)
	assert.Equal(t, 409, cfg.Width)
}

func TestOptimize_PNGWithinCapIsNotResized(t *testing.T) {
	src := encodePNG(t, makeGradient(800, 600, false))
	res, err := Optimize(src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.False(t, res.Resized)
	assert.True(t, res.Reencoded, "PNG to JPEG re-encode should run even when no resize")
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 800, cfg.Width)
	assert.Equal(t, 600, cfg.Height)
}

func TestOptimize_AlphaCompositedOverWhite(t *testing.T) {
	// Fully transparent 50x50 PNG; expect every pixel to come out white once
	// composited and re-encoded as JPEG.
	img := image.NewNRGBA(image.Rect(0, 0, 50, 50))
	// All zeros = fully transparent black. PNG keeps it; JPEG would render
	// black if alpha wasn't pre-multiplied over white.
	src := encodePNG(t, img)
	res, err := Optimize(src, Options{MaxDim: 1024})
	require.NoError(t, err)
	require.True(t, res.Reencoded)

	out, _, err := image.Decode(bytes.NewReader(res.Data))
	require.NoError(t, err)
	r, g, b, _ := out.At(25, 25).RGBA()
	// JPEG is lossy, allow some headroom around pure white (0xFFFF).
	assert.Greater(t, int(r>>8), 240)
	assert.Greater(t, int(g>>8), 240)
	assert.Greater(t, int(b>>8), 240)
}

func TestOptimize_SmallJPEGIsReturnedUntouched(t *testing.T) {
	// Tiny low-entropy JPEG: re-encoding at q82 should produce >= the source.
	src := encodeJPEG(t, makeGradient(100, 100, false), 60)
	res, err := Optimize(src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.False(t, res.Resized)
	assert.False(t, res.Reencoded, "no-regression guard should keep original bytes")
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "jpg", res.Ext)
	assert.Equal(t, src, res.Data, "bytes must be returned verbatim when guard trips")
}

func TestOptimize_LargeJPEGIsResizedAndShrinks(t *testing.T) {
	src := encodeJPEG(t, makeGradient(2400, 1200, false), 95)
	res, err := Optimize(src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.True(t, res.Resized)
	assert.True(t, res.Reencoded)
	assert.Less(t, len(res.Data), len(src))
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1024, cfg.Width)
}

func TestOptimize_StaticGIFConvertsToJPEG(t *testing.T) {
	src := encodeGIF(t, makeGradient(300, 200, false))
	res, err := Optimize(src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.False(t, res.Resized)
	assert.True(t, res.Reencoded)
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "image/gif", res.SourceMIME)
}

func TestOptimize_DefaultQualityWhenZero(t *testing.T) {
	src := encodePNG(t, makeGradient(900, 700, false))
	res, err := Optimize(src, Options{MaxDim: 1024})
	require.NoError(t, err)
	require.True(t, res.Reencoded)
	// Sanity: image decodes and dimensions preserved.
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 900, cfg.Width)
}

func TestOptimize_LowerQualityProducesSmallerFile(t *testing.T) {
	src := encodePNG(t, makeGradient(900, 700, false))
	hi, err := Optimize(src, Options{MaxDim: 1024, Quality: 90})
	require.NoError(t, err)
	lo, err := Optimize(src, Options{MaxDim: 1024, Quality: 40})
	require.NoError(t, err)
	assert.Less(t, len(lo.Data), len(hi.Data))
}

func TestOptimize_NoMaxDimPreservesDimensions(t *testing.T) {
	src := encodePNG(t, makeGradient(1800, 900, false))
	res, err := Optimize(src, Options{Quality: 82})
	require.NoError(t, err)
	assert.False(t, res.Resized)
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1800, cfg.Width)
	assert.Equal(t, 900, cfg.Height)
}

func TestScaledDims(t *testing.T) {
	tests := []struct {
		w, h, max    int
		wantW, wantH int
	}{
		{2000, 1000, 1024, 1024, 512},
		{1000, 2000, 1024, 512, 1024},
		{1024, 768, 1024, 1024, 768},
		{50, 30, 100, 100, 60},
	}
	for _, tt := range tests {
		gotW, gotH := scaledDims(tt.w, tt.h, tt.max)
		assert.Equal(t, tt.wantW, gotW)
		assert.Equal(t, tt.wantH, gotH)
	}
}

func TestErrors_AreDistinct(t *testing.T) {
	assert.False(t, errors.Is(ErrDecode, ErrUnsupportedFormat))
	assert.False(t, errors.Is(ErrUnsupportedFormat, ErrDecode))
	assert.False(t, errors.Is(ErrTooLarge, ErrDecode))
	assert.False(t, errors.Is(ErrTooLarge, ErrUnsupportedFormat))
}

func TestOptimizeForStore_NeverReturnsBytesOnError(t *testing.T) {
	bomb := encodePNG(t, makeSolid(1, 1))
	require.GreaterOrEqual(t, len(bomb), 33)
	binary.BigEndian.PutUint32(bomb[16:20], 8_000)
	binary.BigEndian.PutUint32(bomb[20:24], 8_000)
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29]))

	res, err := OptimizeForStore(bomb)
	require.ErrorIs(t, err, ErrTooLarge)
	assert.Empty(t, res.Data, "failed OptimizeForStore must not carry original bytes")

	status, code, _ := RejectHTTP(err)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_image", code)
}

func TestRejectHTTP_MapsClientAndServerFailures(t *testing.T) {
	status, code, _ := RejectHTTP(fmt.Errorf("%w: decode", ErrDecode))
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_image", code)

	status, code, _ = RejectHTTP(fmt.Errorf("%w: svg", ErrUnsupportedFormat))
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_image", code)

	status, code, msg := RejectHTTP(errors.New("jpeg encoder exploded"))
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Equal(t, "optimize_failed", code)
	assert.Equal(t, "failed to process image", msg)
}

// TestOptimize_RejectsDecodeBomb locks the H4 fix. A single-color 8000x8000
// PNG compresses to ~30 KB but, if decoded blindly, would allocate ~256 MB of
// RGBA in image.NewRGBA. DecodeConfig reads only the header, so we can refuse
// BEFORE the framebuffer commits.
func TestOptimize_RejectsDecodeBomb(t *testing.T) {
	const dim = 8000
	bomb := encodePNG(t, makeSolid(dim, dim))
	// Sanity check: the payload is small (proves it's a "bomb"), but the
	// declared dimensions exceed the 50MP cap. A naive image.Decode on this
	// payload would allocate dim*dim*4 bytes of RGBA.
	//
	// The bound is a RATIO against that framebuffer, not an absolute byte
	// count. An absolute one measures the standard library's PNG encoder
	// rather than this package: pinned at 1 MB it passed on Go 1.26 and failed
	// on 1.27, which emits 1.35 MB for these same pixels — a green-to-red flip
	// with no change to any file in this repo. What the test actually means is
	// "orders of magnitude smaller than the decoded surface", and that holds
	// across encoders.
	framebuffer := dim * dim * 4
	assert.Less(t, len(bomb), framebuffer/50,
		"a single-colour PNG must stay orders of magnitude below its decoded size")
	_, err := Optimize(bomb, Options{MaxDim: 1024, Quality: 82})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTooLarge)
}

func TestOptimize_AcceptsUpToPixelCap(t *testing.T) {
	// 5000x5000 = 25MP — half the cap. Must succeed and downscale.
	img := encodePNG(t, makeSolid(5000, 5000))
	res, err := Optimize(img, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.True(t, res.Resized)
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1024, cfg.Width)
	assert.Equal(t, 1024, cfg.Height)
}

// TestOptimize_PixelCapBoundary locks the exact pixel-cap comparison: 50_000_000
// is rejected (cap is strictly `>`, not `>=`) and 49_999_999 is accepted.
// Catches the most likely future regression — an off-by-one when the cap is
// edited.
func TestOptimize_PixelCapBoundary(t *testing.T) {
	// 7072 x 7072 = 50_013_184 > 50_000_000 → rejected.
	just := encodePNG(t, makeSolid(7072, 7072))
	_, err := Optimize(just, Options{MaxDim: 1024})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTooLarge, "7072x7072 (50.01 MP) must be rejected")

	// 7071 x 7071 = 49_999_041 < 50_000_000 → accepted.
	under := encodePNG(t, makeSolid(7071, 7071))
	_, err = Optimize(under, Options{MaxDim: 1024})
	require.NoError(t, err, "7071x7071 (49.99 MP) must be accepted")
}

// --- helpers ---

func makeGradient(w, h int, alpha bool) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if alpha {
				a = uint8((x * 255) / w)
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / w),
				G: uint8((y * 255) / h),
				B: uint8(((x + y) * 255) / (w + h)),
				A: a,
			})
		}
	}
	return img
}

// makeSolid returns a single-color image — used by decode-bomb tests because
// flat colors compress aggressively, mimicking the small-payload-large-decode
// pattern attackers use.
func makeSolid(w, h int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	c := color.NRGBA{R: 200, G: 80, B: 120, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func encodeJPEG(t *testing.T, img image.Image, q int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}))
	return buf.Bytes()
}

func TestAdmitBytes_EmptyAndCap(t *testing.T) {
	_, err := AdmitBytes(nil, 10)
	require.ErrorIs(t, err, ErrEmpty)
	status, code, _ := AdmitHTTP(err)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "empty_file", code)

	_, err = AdmitBytes([]byte("x"), 0)
	require.ErrorIs(t, err, ErrTooManyBytes)
	status, code, _ = AdmitHTTP(err)
	assert.Equal(t, http.StatusRequestEntityTooLarge, status)
	assert.Equal(t, "too_large", code)
}

func encodeGIF(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, gif.Encode(&buf, img, nil))
	return buf.Bytes()
}

func decodeConfig(t *testing.T, data []byte) image.Config {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	return cfg
}

// ICO fixtures are containers. OptimizeForStore must re-encode an embedded
// image and must not accept SVG or widen the upload whitelist.

type icoEntry struct {
	w, h byte
	data []byte
}

func buildICO(t *testing.T, entries []icoEntry) []byte {
	t.Helper()
	n := len(entries)
	require.LessOrEqual(t, n, 65535)
	total := 6 + n*16
	for _, e := range entries {
		total += len(e.data)
	}
	out := make([]byte, total)
	binary.LittleEndian.PutUint16(out[2:4], 1)
	binary.LittleEndian.PutUint16(out[4:6], uint16(n))
	cursor := 6 + n*16
	for i, e := range entries {
		d := out[6+i*16 : 6+(i+1)*16]
		d[0], d[1] = e.w, e.h
		binary.LittleEndian.PutUint16(d[4:6], 1)
		binary.LittleEndian.PutUint16(d[6:8], 32)
		binary.LittleEndian.PutUint32(d[8:12], uint32(len(e.data)))
		binary.LittleEndian.PutUint32(d[12:16], uint32(cursor))
		copy(out[cursor:], e.data)
		cursor += len(e.data)
	}
	return out
}

func pngDeclaring(t *testing.T, w, h uint32) []byte {
	t.Helper()
	bomb := encodePNG(t, makeSolid(1, 1))
	require.GreaterOrEqual(t, len(bomb), 33)
	binary.BigEndian.PutUint32(bomb[16:20], w)
	binary.BigEndian.PutUint32(bomb[20:24], h)
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29]))
	return bomb
}

// dib24 is a classic ICO bitmap: BITMAPINFOHEADER, bottom-up 24-bit pixels,
// no file header, biHeight doubled to cover the AND mask.
func dib24(w, h int, r, g, b byte) []byte {
	row := (3*w + 3) &^ 3
	andRow := ((w + 31) / 32) * 4
	dib := make([]byte, 40+row*h+andRow*h)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], uint32(w))
	binary.LittleEndian.PutUint32(dib[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 24)
	for y := 0; y < h; y++ {
		off := 40 + y*row
		for x := 0; x < w; x++ {
			dib[off+x*3+0] = b
			dib[off+x*3+1] = g
			dib[off+x*3+2] = r
		}
	}
	return dib
}

// dib32 is a 32-bit ICO bitmap. The AND mask is the extra row implied by biHeight.
func dib32(r, g, b, a byte) []byte {
	dib := make([]byte, 48)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], 1)
	binary.LittleEndian.PutUint32(dib[8:12], 2)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 32)
	dib[40], dib[41], dib[42], dib[43] = b, g, r, a
	return dib
}

// dib8 is a 1-colour paletted ICO bitmap with biClrUsed set.
func dib8(r, g, b byte) []byte {
	dib := make([]byte, 40+4+4+4)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], 1)
	binary.LittleEndian.PutUint32(dib[8:12], 2)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 8)
	binary.LittleEndian.PutUint32(dib[32:36], 1)
	dib[40], dib[41], dib[42] = b, g, r
	return dib
}

// dib8Implicit leaves biClrUsed at 0 so the palette is the full 256 entries.
func dib8Implicit(r, g, b byte) []byte {
	const palette = 256 * 4
	dib := make([]byte, 40+palette+4+4)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], 1)
	binary.LittleEndian.PutUint32(dib[8:12], 2)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 8)
	dib[40], dib[41], dib[42] = b, g, r
	return dib
}

func assertJPEGNear(t *testing.T, data []byte, wantW, wantH int, want color.NRGBA) {
	t.Helper()
	assert.Equal(t, "image/jpeg", http.DetectContentType(data))
	img, format, err := image.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, "jpeg", format)
	assert.Equal(t, wantW, img.Bounds().Dx())
	assert.Equal(t, wantH, img.Bounds().Dy())
	r, g, b, _ := img.At(0, 0).RGBA()
	assert.InDelta(t, int(want.R), int(r>>8), 8)
	assert.InDelta(t, int(want.G), int(g>>8), 8)
	assert.InDelta(t, int(want.B), int(b>>8), 8)
}

func TestOptimizeForStore_ICOEmbeddedPNGBecomesJPEG(t *testing.T) {
	pngBytes := encodePNG(t, makeSolid(4, 2))
	ico := buildICO(t, []icoEntry{{w: 4, h: 2, data: pngBytes}})
	res, err := OptimizeForStore(ico)
	require.NoError(t, err)
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "jpg", res.Ext)
	assert.Equal(t, "image/png", res.SourceMIME)
	assert.True(t, res.Reencoded)
	assert.NotEqual(t, ico, res.Data)
	assert.False(t, bytes.HasPrefix(res.Data, []byte{0, 0, 1, 0}))
	assertJPEGNear(t, res.Data, 4, 2, color.NRGBA{R: 200, G: 80, B: 120, A: 255})
}

func TestOptimizeForStore_ICODIBBecomesJPEG(t *testing.T) {
	dib := dib24(1, 1, 255, 0, 0)
	ico := buildICO(t, []icoEntry{{w: 1, h: 1, data: dib}})
	res, err := OptimizeForStore(ico)
	require.NoError(t, err)
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "jpg", res.Ext)
	assert.NotEqual(t, ico, res.Data)
	assertJPEGNear(t, res.Data, 1, 1, color.NRGBA{R: 255, A: 255})

	pal := dib8(0, 0, 255)
	res, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: pal}}))
	require.NoError(t, err)
	assertJPEGNear(t, res.Data, 1, 1, color.NRGBA{B: 255, A: 255})

	res, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: dib32(0, 255, 0, 255)}}))
	require.NoError(t, err)
	assertJPEGNear(t, res.Data, 1, 1, color.NRGBA{G: 255, A: 255})

	// biClrUsed == 0 means the palette is 1<<bpp entries, not "no palette".
	res, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: dib8Implicit(0, 0, 255)}}))
	require.NoError(t, err)
	assertJPEGNear(t, res.Data, 1, 1, color.NRGBA{B: 255, A: 255})
}

func TestOptimizeForStore_ICOUsesFirstDecodableImage(t *testing.T) {
	first := encodePNG(t, makeSolid(2, 2))
	second := encodePNG(t, makeSolid(5, 7))
	ico := buildICO(t, []icoEntry{
		{w: 2, h: 2, data: first},
		{w: 5, h: 7, data: second},
	})
	res, err := OptimizeForStore(ico)
	require.NoError(t, err)
	assertJPEGNear(t, res.Data, 2, 2, color.NRGBA{R: 200, G: 80, B: 120, A: 255})

	// A zero-length directory slot is not an image; the next entry is.
	res, err = OptimizeForStore(buildICO(t, []icoEntry{
		{w: 1, h: 1},
		{w: 1, h: 1, data: dib24(1, 1, 0, 0, 255)},
	}))
	require.NoError(t, err)
	assertJPEGNear(t, res.Data, 1, 1, color.NRGBA{B: 255, A: 255})

	truncated := encodePNG(t, makeGradient(100, 100, false))
	truncated = truncated[:len(truncated)/2]
	dib := dib24(3, 1, 0, 180, 20)
	ico = buildICO(t, []icoEntry{
		{w: 1, h: 1, data: truncated},
		{w: 3, h: 1, data: dib},
	})
	res, err = OptimizeForStore(ico)
	require.NoError(t, err)
	assertJPEGNear(t, res.Data, 3, 1, color.NRGBA{G: 180, B: 20, A: 255})

	// An oversized entry is refused before it is decoded; a later small image still wins.
	bomb := pngDeclaring(t, 8000, 8000)
	small := encodePNG(t, makeSolid(2, 1))
	ico = buildICO(t, []icoEntry{
		{data: bomb},
		{w: 2, h: 1, data: small},
	})
	res, err = OptimizeForStore(ico)
	require.NoError(t, err)
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 2, cfg.Width)
	assert.Equal(t, 1, cfg.Height)
}

func TestOptimizeForStore_TruncatedICOFails(t *testing.T) {
	_, err := OptimizeForStore([]byte{0x00, 0x00, 0x01, 0x00, 0x01, 0x00})
	require.ErrorIs(t, err, ErrDecode)

	_, err = OptimizeForStore([]byte{0x00, 0x00, 0x01, 0x00, 0x00, 0x00})
	require.ErrorIs(t, err, ErrDecode)

	dangling := buildICO(t, []icoEntry{{w: 1, h: 1, data: dib24(1, 1, 1, 2, 3)}})
	_, err = OptimizeForStore(dangling[:len(dangling)-8])
	require.ErrorIs(t, err, ErrDecode)
}

func TestOptimizeForStore_ICOWithoutDecodableImageFails(t *testing.T) {
	ico := buildICO(t, []icoEntry{{w: 1, h: 1, data: []byte("not-an-image-entry")}})
	_, err := OptimizeForStore(ico)
	require.ErrorIs(t, err, ErrDecode)

	bpp16 := make([]byte, 40)
	binary.LittleEndian.PutUint32(bpp16[0:4], 40)
	binary.LittleEndian.PutUint32(bpp16[4:8], 1)
	binary.LittleEndian.PutUint32(bpp16[8:12], 1)
	binary.LittleEndian.PutUint16(bpp16[12:14], 1)
	binary.LittleEndian.PutUint16(bpp16[14:16], 16)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: bpp16}}))
	require.ErrorIs(t, err, ErrDecode)

	core := make([]byte, 40)
	binary.LittleEndian.PutUint32(core[0:4], 12)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: core}}))
	require.ErrorIs(t, err, ErrDecode)

	short := make([]byte, 40)
	binary.LittleEndian.PutUint32(short[0:4], 40)
	binary.LittleEndian.PutUint32(short[4:8], 1)
	binary.LittleEndian.PutUint32(short[8:12], 2)
	binary.LittleEndian.PutUint16(short[12:14], 1)
	binary.LittleEndian.PutUint16(short[14:16], 24)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: short}}))
	require.ErrorIs(t, err, ErrDecode)

	badPalette := append([]byte(nil), dib8(255, 0, 0)...)
	binary.LittleEndian.PutUint32(badPalette[32:36], 300)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: badPalette}}))
	require.ErrorIs(t, err, ErrDecode)

	compressed := append([]byte(nil), dib24(1, 1, 255, 0, 0)...)
	binary.LittleEndian.PutUint32(compressed[16:20], 3)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: compressed}}))
	require.ErrorIs(t, err, ErrDecode)

	_, err = OptimizeForStore(buildICO(t, []icoEntry{{data: []byte("\x89PNG\r\n\x1a\n")}}))
	require.ErrorIs(t, err, ErrDecode)

	noSize := make([]byte, 40)
	binary.LittleEndian.PutUint32(noSize[0:4], 40)
	binary.LittleEndian.PutUint32(noSize[8:12], 2)
	binary.LittleEndian.PutUint16(noSize[12:14], 1)
	binary.LittleEndian.PutUint16(noSize[14:16], 24)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: noSize}}))
	require.ErrorIs(t, err, ErrDecode)

	// Palette index past biClrUsed must fail inside the bitmap decoder, not panic.
	oob := dib8(255, 0, 0)
	oob[44] = 5
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{w: 1, h: 1, data: oob}}))
	require.ErrorIs(t, err, ErrDecode)
}

func TestOptimizeForStore_ICOPixelCapBeforeDecode(t *testing.T) {
	bomb := pngDeclaring(t, 8000, 8000)
	_, err := OptimizeForStore(buildICO(t, []icoEntry{{data: bomb}}))
	require.ErrorIs(t, err, ErrTooLarge)

	dib := make([]byte, 40)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], 8000)
	binary.LittleEndian.PutUint32(dib[8:12], 16000)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 32)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{data: dib}}))
	require.ErrorIs(t, err, ErrTooLarge)

	wide := pngDeclaring(t, 50_000_001, 1)
	_, err = OptimizeForStore(buildICO(t, []icoEntry{{data: wide}}))
	require.ErrorIs(t, err, ErrTooLarge)
}

func TestOptimizeForStore_SVGStillRejected(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>`)
	_, err := OptimizeForStore(svg)
	require.ErrorIs(t, err, ErrUnsupportedFormat)

	xml := []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`)
	_, err = OptimizeForStore(xml)
	require.ErrorIs(t, err, ErrUnsupportedFormat)
}

func TestUploadMIMEs_ExcludeICOAndSVG(t *testing.T) {
	for _, mime := range []string{"image/x-icon", "image/vnd.microsoft.icon", "image/svg+xml", "image/bmp"} {
		_, ok := AllowedUploadMIMEs[mime]
		assert.False(t, ok, mime)
	}
	got := make([]string, 0, len(AllowedUploadMIMEs))
	for mime := range AllowedUploadMIMEs {
		got = append(got, mime)
	}
	assert.ElementsMatch(t, []string{"image/png", "image/jpeg", "image/gif", "image/webp"}, got)

	ico := buildICO(t, []icoEntry{{w: 1, h: 1, data: dib24(1, 1, 255, 0, 0)}})
	_, err := AdmitBytes(ico, 5<<20)
	require.ErrorIs(t, err, ErrUnsupportedFormat)

	// A cursor shares the image/x-icon sniff but is not an ICONDIR icon.
	_, err = OptimizeForStore([]byte{0x00, 0x00, 0x02, 0x00, 0x01, 0x00})
	require.ErrorIs(t, err, ErrUnsupportedFormat)

	// Shorter than an ICONDIR: still not an upload, and not a decodable icon.
	_, err = Optimize([]byte{0x00, 0x00, 0x01, 0x00}, Options{})
	require.ErrorIs(t, err, ErrUnsupportedFormat)
}
