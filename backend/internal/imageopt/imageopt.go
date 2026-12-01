// Package imageopt downscales and re-encodes user uploads and screenshots
// before they reach the object store. Output is always JPEG — lossy is fine because the
// frontend uses these as 150 px thumbnails. Transparency is composited over
// white; animated GIFs collapse to their first frame.
package imageopt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"

	xdraw "golang.org/x/image/draw"

	// Register decoders so image.Decode dispatches by sniffed format.
	_ "golang.org/x/image/webp"
	_ "image/gif"
	_ "image/png"
)

// ErrUnsupportedFormat is returned when the bytes don't sniff to one of the
// four image MIME types Foldex accepts.
var ErrUnsupportedFormat = errors.New("imageopt: unsupported source format")

// ErrDecode wraps decoder errors (truncated/corrupt payloads).
var ErrDecode = errors.New("imageopt: decode failed")

const (
	defaultQuality = 82
	jpegMIME       = "image/jpeg"
	jpegExt        = "jpg"

	// maxPixels caps decoded image AREA, which bounds decode CPU time. It
	// does not bound memory on its own — bytes per pixel depend on the colour
	// model (1 for grey, 8 for 16-bit RGB) — so Optimize also refuses any
	// image whose estimated decode footprint exceeds the whole decode budget
	// (budget.go, estimate.go). A ~50 KB PNG can declare 60000x60000; 50 MP
	// still covers any consumer phone camera at 8 bits, while a 16-bit image
	// now tops out where its bytes, not its pixels, hit the budget (5200x5200,
	// 27 MP, for 16-bit RGB at the 256 MiB default — measured in
	// TestOptimize_16BitCeilingIsSetByBytesNotPixels).
	maxPixels = 50_000_000
)

// ErrTooLarge is returned when an image's declared pixel area would exceed
// maxPixels, or its estimated decode memory would exceed the whole decode
// budget. Both are decided from the header, BEFORE image.Decode allocates the
// framebuffer.
var ErrTooLarge = errors.New("imageopt: image dimensions exceed limit")

// AllowedUploadMIMEs is the single closed whitelist of MIME types accepted for
// user uploads and Optimize. SVG is intentionally excluded (executable script).
// Handlers (links.ScreenshotHandler, notes.ImageHandler) import this map —
// do not fork another copy.
var AllowedUploadMIMEs = map[string]string{
	"image/png":  "png",
	jpegMIME:     "jpg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

// supportedInputs aliases AllowedUploadMIMEs for Optimize internals.
var supportedInputs = AllowedUploadMIMEs

// Options tunes Optimize. Zero values mean "use defaults".
type Options struct {
	MaxDim  int // longest side in pixels; 0 disables resize
	Quality int // JPEG quality 1-100; 0 → defaultQuality
}

// Result is what callers write to storage.
type Result struct {
	Data        []byte
	ContentType string
	Ext         string
	SourceMIME  string
	Resized     bool
	Reencoded   bool
}

// Optimize decodes data, downscales when any side exceeds MaxDim, composites
// transparency over white, and re-encodes to JPEG. If re-encoding would not
// shrink an already-small payload, returns the source bytes untouched.
//
// The decode runs inside the process-wide memory budget: ctx bounds the wait
// for room (together with budgetWait), and a full budget yields ErrBusy.
func Optimize(ctx context.Context, data []byte, opts Options) (Result, error) {
	if len(data) == 0 {
		return Result{}, fmt.Errorf("%w: empty input", ErrUnsupportedFormat)
	}

	mime := http.DetectContentType(data)
	srcExt, ok := supportedInputs[mime]
	if !ok {
		return Result{}, fmt.Errorf("%w: %s", ErrUnsupportedFormat, mime)
	}

	// DecodeConfig reads only the header (a few hundred bytes typically) so we
	// can reject decode bombs without paying the full-buffer allocation. Must
	// happen BEFORE image.Decode — that call commits the framebuffer.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrDecode, err)
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return Result{}, fmt.Errorf("%w: %dx%d (%d pixels) > %d", ErrTooLarge, cfg.Width, cfg.Height, int64(cfg.Width)*int64(cfg.Height), maxPixels)
	}

	// Charge the budget by BYTES, from the same header. An image whose
	// estimate exceeds the whole budget could never be admitted, so it is
	// refused as too large instead of waiting for room that cannot exist.
	b := current.Load()
	need := estimateBytes(format, cfg, data, opts.MaxDim)
	if need > b.total {
		return Result{}, fmt.Errorf("%w: %dx%d %s needs ~%d MiB to decode, budget is %d MiB", ErrTooLarge, cfg.Width, cfg.Height, format, need>>20, b.total>>20)
	}
	release, err := b.acquire(ctx, need)
	if err != nil {
		return Result{}, err
	}
	defer release()

	dst, resized, err := render(data, opts.MaxDim)
	if err != nil {
		return Result{}, err
	}

	quality := opts.Quality
	if quality <= 0 {
		quality = defaultQuality
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
		return Result{}, fmt.Errorf("imageopt: encode jpeg: %w", err)
	}

	// No-regression guard, scoped to JPEG sources only. A small already-tuned
	// JPEG can grow under default settings, in which case we keep the source.
	// PNG/GIF/WebP always re-encode — we want predictable .jpg keys in the object store
	// even when DEFLATE happens to beat JPEG on a synthetic gradient.
	if mime == jpegMIME && !resized && buf.Len() >= len(data) {
		return Result{
			Data:        data,
			ContentType: mime,
			Ext:         srcExt,
			SourceMIME:  mime,
			Resized:     false,
			Reencoded:   false,
		}, nil
	}

	return Result{
		Data:        buf.Bytes(),
		ContentType: jpegMIME,
		Ext:         jpegExt,
		SourceMIME:  mime,
		Resized:     resized,
		Reencoded:   true,
	}, nil
}

const (
	storeMaxDim  = 1024
	storeQuality = defaultQuality
)

// OptimizeForStore is the single re-encode entry for note uploads, link
// image uploads, screenshots and the preview worker. A non-nil error means
// the original bytes must not be stored — there is no fallback Result
// (INV-076, INV-077).
func OptimizeForStore(ctx context.Context, data []byte) (Result, error) {
	return Optimize(ctx, data, Options{MaxDim: storeMaxDim, Quality: storeQuality})
}

var (
	ErrEmpty        = errors.New("imageopt: empty upload")
	ErrTooManyBytes = errors.New("imageopt: upload exceeds size cap")
)

func AdmitBytes(ctx context.Context, data []byte, maxBytes int64) (Result, error) {
	if len(data) == 0 {
		return Result{}, ErrEmpty
	}
	if int64(len(data)) > maxBytes {
		return Result{}, ErrTooManyBytes
	}
	if _, ok := AllowedUploadMIMEs[http.DetectContentType(data)]; !ok {
		return Result{}, ErrUnsupportedFormat
	}
	return OptimizeForStore(ctx, data)
}

func AdmitHTTP(err error) (status int, code, message string) {
	switch {
	case errors.Is(err, ErrEmpty):
		return http.StatusBadRequest, "empty_file", "uploaded file is empty"
	case errors.Is(err, ErrTooManyBytes):
		return http.StatusRequestEntityTooLarge, "too_large", "image exceeds 5MB limit"
	case errors.Is(err, ErrUnsupportedFormat):
		return http.StatusUnsupportedMediaType, "invalid_mime", "file must be a PNG, JPEG, GIF, or WebP image"
	default:
		return RejectHTTP(err)
	}
}

// RejectHTTP maps an Optimize/OptimizeForStore error to the JSON envelope
// handlers write. Client-caused failures (too large, undecodable,
// unsupported) are 400 invalid_image; a full decode budget is 503
// image_busy (pair it with SetRetryAfter); anything else is 500.
func RejectHTTP(err error) (status int, code, message string) {
	if errors.Is(err, ErrBusy) {
		return http.StatusServiceUnavailable, "image_busy", "image processing is busy, retry shortly"
	}
	if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrDecode) || errors.Is(err, ErrUnsupportedFormat) {
		return http.StatusBadRequest, "invalid_image", "invalid image"
	}
	return http.StatusInternalServerError, "optimize_failed", "failed to process image"
}

// render decodes data and draws it, flattened over white and downscaled to
// maxDim when larger, into a fresh RGBA. The caller holds the budget.
func render(data []byte, maxDim int) (*image.RGBA, bool, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrDecode, err)
	}

	srcBounds := src.Bounds()
	srcW, srcH := srcBounds.Dx(), srcBounds.Dy()
	dstW, dstH := srcW, srcH
	resized := false
	if maxDim > 0 && (srcW > maxDim || srcH > maxDim) {
		dstW, dstH = scaledDims(srcW, srcH, maxDim)
		resized = true
	}

	// White-filled RGBA target. JPEG can't carry alpha, so any source
	// transparency must be flattened. draw.Over blends correctly.
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	if !resized {
		draw.Draw(dst, dst.Bounds(), src, srcBounds.Min, draw.Over)
		return dst, false, nil
	}
	if k := prescaleFactor(srcW, srcH, maxDim); k > 1 {
		src = boxShrink(src, k)
		srcBounds = src.Bounds()
	}
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, srcBounds, xdraw.Over, nil)
	return dst, true, nil
}

// scaledDims returns the new (w, h) so the longest side equals maxDim and the
// aspect ratio is preserved.
func scaledDims(w, h, maxDim int) (int, int) {
	if w >= h {
		ratio := float64(maxDim) / float64(w)
		nh := int(float64(h) * ratio)
		if nh < 1 {
			nh = 1
		}
		return maxDim, nh
	}
	ratio := float64(maxDim) / float64(h)
	nw := int(float64(w) * ratio)
	if nw < 1 {
		nw = 1
	}
	return nw, maxDim
}
