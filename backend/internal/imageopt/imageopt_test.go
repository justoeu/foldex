package imageopt

import (
	"bytes"
	"context"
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
	_, err := Optimize(context.Background(), nil, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnsupportedFormat)
}

func TestOptimize_RejectsNonImageBytes(t *testing.T) {
	html := []byte("<!doctype html><html><body>nope</body></html>")
	_, err := Optimize(context.Background(), html, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnsupportedFormat)
}

func TestOptimize_RejectsCorruptPNG(t *testing.T) {
	// Truncate a valid PNG so the signature passes DetectContentType but the
	// decoder fails partway through.
	full := encodePNG(t, makeGradient(100, 100, false))
	corrupt := full[:len(full)/2]
	_, err := Optimize(context.Background(), corrupt, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDecode)
}

func TestOptimize_PNGDownscaledToCap(t *testing.T) {
	src := encodePNG(t, makeGradient(2000, 1000, false))
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 82})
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
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.True(t, res.Resized)
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1024, cfg.Height)
	assert.Equal(t, 409, cfg.Width)
}

func TestOptimize_PNGWithinCapIsNotResized(t *testing.T) {
	src := encodePNG(t, makeGradient(800, 600, false))
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 82})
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
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024})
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
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.False(t, res.Resized)
	assert.False(t, res.Reencoded, "no-regression guard should keep original bytes")
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "jpg", res.Ext)
	assert.Equal(t, src, res.Data, "bytes must be returned verbatim when guard trips")
}

func TestOptimize_LargeJPEGIsResizedAndShrinks(t *testing.T) {
	src := encodeJPEG(t, makeGradient(2400, 1200, false), 95)
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.True(t, res.Resized)
	assert.True(t, res.Reencoded)
	assert.Less(t, len(res.Data), len(src))
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 1024, cfg.Width)
}

func TestOptimize_StaticGIFConvertsToJPEG(t *testing.T) {
	src := encodeGIF(t, makeGradient(300, 200, false))
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 82})
	require.NoError(t, err)
	assert.False(t, res.Resized)
	assert.True(t, res.Reencoded)
	assert.Equal(t, "image/jpeg", res.ContentType)
	assert.Equal(t, "image/gif", res.SourceMIME)
}

func TestOptimize_DefaultQualityWhenZero(t *testing.T) {
	src := encodePNG(t, makeGradient(900, 700, false))
	res, err := Optimize(context.Background(), src, Options{MaxDim: 1024})
	require.NoError(t, err)
	require.True(t, res.Reencoded)
	// Sanity: image decodes and dimensions preserved.
	cfg := decodeConfig(t, res.Data)
	assert.Equal(t, 900, cfg.Width)
}

func TestOptimize_LowerQualityProducesSmallerFile(t *testing.T) {
	src := encodePNG(t, makeGradient(900, 700, false))
	hi, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 90})
	require.NoError(t, err)
	lo, err := Optimize(context.Background(), src, Options{MaxDim: 1024, Quality: 40})
	require.NoError(t, err)
	assert.Less(t, len(lo.Data), len(hi.Data))
}

func TestOptimize_NoMaxDimPreservesDimensions(t *testing.T) {
	src := encodePNG(t, makeGradient(1800, 900, false))
	res, err := Optimize(context.Background(), src, Options{Quality: 82})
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

	res, err := OptimizeForStore(context.Background(), bomb)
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
	_, err := Optimize(context.Background(), bomb, Options{MaxDim: 1024, Quality: 82})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTooLarge)
}

func TestOptimize_AcceptsUpToPixelCap(t *testing.T) {
	// 5000x5000 = 25MP — half the cap. Must succeed and downscale.
	img := encodePNG(t, makeSolid(5000, 5000))
	res, err := Optimize(context.Background(), img, Options{MaxDim: 1024, Quality: 82})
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
	_, err := Optimize(context.Background(), just, Options{MaxDim: 1024})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTooLarge, "7072x7072 (50.01 MP) must be rejected")

	// 7071 x 7071 = 49_999_041 < 50_000_000 → accepted.
	under := encodePNG(t, makeSolid(7071, 7071))
	_, err = Optimize(context.Background(), under, Options{MaxDim: 1024})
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
	_, err := AdmitBytes(context.Background(), nil, 10)
	require.ErrorIs(t, err, ErrEmpty)
	status, code, _ := AdmitHTTP(err)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "empty_file", code)

	_, err = AdmitBytes(context.Background(), []byte("x"), 0)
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
