package imageopt

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"foldex/internal/testsupport"
)

// These tests decode real images — some of them hundreds of megabytes once
// decoded — and measure what the process actually allocated, because the
// budget is only as good as the estimate it charges. None of them may call
// t.Parallel: the allocation counters are process-wide.

const mib = 1 << 20

// swapBudget installs a budget for one test and restores the previous one.
func swapBudget(t *testing.T, total int64, wait time.Duration) *budget {
	t.Helper()
	prev := current.Load()
	b := newBudget(total, wait)
	current.Store(b)
	t.Cleanup(func() { current.Store(prev) })
	return b
}

type allocation struct {
	total     uint64 // runtime.MemStats.TotalAlloc delta: every byte allocated
	peakInuse uint64 // highest HeapInuse sampled while fn ran
	baseInuse uint64
}

// measure runs fn with a clean heap and reports the bytes it allocated. Total
// allocation is an upper bound on the peak live heap fn could have reached,
// so "TotalAlloc ≤ estimate" is the strict form of "never held more than it
// was charged".
func measure(fn func()) allocation {
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapInuse > peak.Load() {
				peak.Store(ms.HeapInuse)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	fn()
	close(stop)
	<-done
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	return allocation{total: after.TotalAlloc - before.TotalAlloc, peakInuse: peak.Load(), baseInuse: before.HeapInuse}
}

func estimateFor(t *testing.T, data []byte, maxDim int) int64 {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	return estimateBytes(format, cfg, data, maxDim)
}

// TestOptimize_16BitWorstCaseIsRefusedBeforeItAllocates is the regression
// this budget exists for. A 7071×7071 16-bit RGB PNG passes the 50 MP area cap
// (49.99 MP), fits a 5 MiB upload with room to spare, and on the pixel-cap-only
// code decoded to a 400 MB RGBA64 plus a 221 MiB CatmullRom buffer — measured
// at 608 MiB allocated for one request. It must now be refused from its header,
// having allocated next to nothing.
func TestOptimize_16BitWorstCaseIsRefusedBeforeItAllocates(t *testing.T) {
	data := testsupport.StreamPNG(t, 7071, 7071, testsupport.PNGRGB, 16, false)
	require.Less(t, len(data), 5<<20, "the attack must fit the upload cap to be an attack")
	require.LessOrEqual(t, int64(7071*7071), int64(maxPixels), "and pass the area cap")

	var err error
	got := measure(func() { _, err = OptimizeForStore(context.Background(), data) })

	require.ErrorIs(t, err, ErrTooLarge)
	status, code, _ := RejectHTTP(err)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_image", code)
	assert.Less(t, got.total, uint64(4*mib), "refusal must come from the header, before any framebuffer")
	t.Logf("7071x7071 16-bit PNG: file %.2f MiB, estimate %d MiB, refused after allocating %.1f KiB",
		float64(len(data))/mib, estimateFor(t, data, storeMaxDim)/mib, float64(got.total)/1024)
}

// TestEstimate_CoversMeasuredAllocation checks the estimate against reality
// for every colour model the decoders produce, at sizes where the image —
// not fixed overhead — dominates. An estimate below the measured allocation
// would let the budget admit more than it holds.
func TestEstimate_CoversMeasuredAllocation(t *testing.T) {
	jpegSrc := encodeJPEG(t, makeGradient(3000, 2000, false), 90)
	grayJPEG := encodeJPEG(t, image.NewGray(image.Rect(0, 0, 3000, 2000)), 90)
	pal := image.NewPaletted(image.Rect(0, 0, 3000, 2000), palette.Plan9)
	var gifBuf bytes.Buffer
	require.NoError(t, gif.Encode(&gifBuf, pal, nil))

	cases := []struct {
		name   string
		data   []byte
		maxDim int
	}{
		{"png rgb8 7071x7071 (8-bit image at the area cap)", testsupport.StreamPNG(t, 7071, 7071, testsupport.PNGRGB, 8, false), storeMaxDim},
		{"png rgb16 4000x4000", testsupport.StreamPNG(t, 4000, 4000, testsupport.PNGRGB, 16, false), storeMaxDim},
		{"png rgba16 interlaced 3000x2000", testsupport.StreamPNG(t, 3000, 2000, testsupport.PNGRGBA, 16, true), storeMaxDim},
		{"png rgba8 interlaced 3000x2000", testsupport.StreamPNG(t, 3000, 2000, testsupport.PNGRGBA, 8, true), storeMaxDim},
		{"png gray8 4000x3000", testsupport.StreamPNG(t, 4000, 3000, testsupport.PNGGray, 8, false), storeMaxDim},
		{"png gray16 4000x3000", testsupport.StreamPNG(t, 4000, 3000, testsupport.PNGGray, 16, false), storeMaxDim},
		{"png grayalpha16 3000x2000", testsupport.StreamPNG(t, 3000, 2000, testsupport.PNGGrayAlpha, 16, false), storeMaxDim},
		{"png paletted 4000x3000", testsupport.StreamPNG(t, 4000, 3000, testsupport.PNGPaletted, 8, false), storeMaxDim},
		{"png tall 600x20000 (no prescale on the short side)", testsupport.StreamPNG(t, 600, 20000, testsupport.PNGRGB, 8, false), storeMaxDim},
		{"png 1500x1500 (CatmullRom without prescale)", testsupport.StreamPNG(t, 1500, 1500, testsupport.PNGRGB, 16, false), storeMaxDim},
		{"png 800x600 (no resize)", testsupport.StreamPNG(t, 800, 600, testsupport.PNGRGB, 8, false), storeMaxDim},
		{"png 2000x1500 with MaxDim 0 (full-size destination)", testsupport.StreamPNG(t, 2000, 1500, testsupport.PNGRGB, 8, false), 0},
		{"jpeg ycbcr 3000x2000", jpegSrc, storeMaxDim},
		{"jpeg gray 3000x2000", grayJPEG, storeMaxDim},
		{"gif 3000x2000", gifBuf.Bytes(), storeMaxDim},
		// tRNS sits after IHDR, where png.DecodeConfig has already stopped
		// reading, and turns Gray/Gray16/RGBA/RGBA64 into NRGBA/NRGBA64.
		{"png gray8+tRNS 4000x3000 (decodes to NRGBA)", testsupport.StreamPNGTransparent(t, 4000, 3000, testsupport.PNGGray, 8, false), storeMaxDim},
		{"png gray16+tRNS 3000x2000 (decodes to NRGBA64)", testsupport.StreamPNGTransparent(t, 3000, 2000, testsupport.PNGGray, 16, false), storeMaxDim},
		{"png gray16+tRNS interlaced 3000x2000", testsupport.StreamPNGTransparent(t, 3000, 2000, testsupport.PNGGray, 16, true), storeMaxDim},
		{"png rgb8+tRNS 4000x3000 (decodes to NRGBA)", testsupport.StreamPNGTransparent(t, 4000, 3000, testsupport.PNGRGB, 8, false), storeMaxDim},
		{"png rgb16+tRNS 3000x2000 (decodes to NRGBA64)", testsupport.StreamPNGTransparent(t, 3000, 2000, testsupport.PNGRGB, 16, false), storeMaxDim},
		// A VP8X header reports YCbCr, but the chunk after it may be VP8L.
		{"webp lossless 3000x2000", testsupport.StreamWebPLossless(t, 3000, 2000, false, 0), storeMaxDim},
		{"webp VP8X-wrapped lossless 3000x2000", testsupport.StreamWebPLossless(t, 3000, 2000, true, 0), storeMaxDim},
		{"webp VP8X-wrapped lossless 16-colour palette 3000x2000", testsupport.StreamWebPLossless(t, 3000, 2000, true, 16), storeMaxDim},
		{"webp lossless 2-colour palette 3000x2000", testsupport.StreamWebPLossless(t, 3000, 2000, false, 2), storeMaxDim},
		{"webp VP8X-wrapped lossless 1500x1000 with MaxDim 0", testsupport.StreamWebPLossless(t, 1500, 1000, true, 16), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			est := estimateFor(t, tc.data, tc.maxDim)
			require.LessOrEqual(t, est, DefaultBudgetBytes, "fixture must be admissible")
			var err error
			got := measure(func() {
				_, err = Optimize(context.Background(), tc.data, Options{MaxDim: tc.maxDim, Quality: storeQuality})
			})
			require.NoError(t, err)
			assert.LessOrEqual(t, got.total, uint64(est),
				"allocated %d B but was charged %d B: the estimate under-counts this format", got.total, est)
			t.Logf("estimate %6.1f MiB, allocated %6.1f MiB (%.0f%%), peak HeapInuse %6.1f MiB over a %.1f MiB baseline",
				float64(est)/mib, float64(got.total)/mib, 100*float64(got.total)/float64(est),
				float64(got.peakInuse)/mib, float64(got.baseInuse)/mib)
		})
	}
}

// TestOptimize_HeaderModelThatUnderstatesTheDecodeIsChargedForTheDecode: two
// headers report a cheaper colour model than the decoder then produces. A grey
// PNG's tRNS chunk comes after IHDR, where png.DecodeConfig stops reading, and
// makes the decoder return NRGBA64 (8 B/px) for what the header calls Gray16
// (2 B/px); a VP8X header reports YCbCr (lossy, 2 B/px) and the decoder then
// accepts a lossless VP8L chunk, NRGBA plus a transform copy. Charged from the
// header alone, the 7071² PNG was admitted at ~150 MiB and allocated ~429 MiB,
// the 7000² WebP admitted at ~147 MiB and allocated ~257 MiB. Charged for
// what actually decodes, both exceed the whole budget and are refused before
// any framebuffer exists.
func TestOptimize_HeaderModelThatUnderstatesTheDecodeIsChargedForTheDecode(t *testing.T) {
	cases := map[string][]byte{
		"png gray16+tRNS 7071x7071":    testsupport.StreamPNGTransparent(t, 7071, 7071, testsupport.PNGGray, 16, false),
		"webp VP8X+VP8L 7000x7000":     testsupport.StreamWebPLossless(t, 7000, 7000, true, 0),
		"webp VP8X+VP8L 7000x7000 pal": testsupport.StreamWebPLossless(t, 7000, 7000, true, 16),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			require.Less(t, len(data), 5<<20, "the attack must fit the upload cap to be an attack")
			var err error
			got := measure(func() { _, err = OptimizeForStore(context.Background(), data) })
			require.ErrorIs(t, err, ErrTooLarge, "charged %d MiB", estimateFor(t, data, storeMaxDim)/mib)
			assert.Less(t, got.total, uint64(4*mib), "refusal must come from the header, before any framebuffer")
		})
	}
}

// TestOptimize_16BitCeilingIsSetByBytesNotPixels pins where the byte budget
// actually cuts: the largest square 16-bit RGB PNG the default budget admits
// decodes within its estimate, and one pixel more per side is ErrTooLarge —
// while an 8-bit image keeps the full 50 MP (the case above).
func TestOptimize_16BitCeilingIsSetByBytesNotPixels(t *testing.T) {
	side := largestAdmittedSquare(t, testsupport.PNGRGB, 16)
	t.Logf("largest admitted 16-bit RGB square at %d MiB: %dx%d = %.1f MP", DefaultBudgetBytes/mib, side, side, float64(side*side)/1e6)
	assert.Less(t, side*side, maxPixels, "16-bit images must be cut by bytes before the area cap")

	over := testsupport.StreamPNG(t, side+1, side+1, testsupport.PNGRGB, 16, false)
	_, err := OptimizeForStore(context.Background(), over)
	require.ErrorIs(t, err, ErrTooLarge)

	at := testsupport.StreamPNG(t, side, side, testsupport.PNGRGB, 16, false)
	est := estimateFor(t, at, storeMaxDim)
	var res Result
	got := measure(func() { res, err = OptimizeForStore(context.Background(), at) })
	require.NoError(t, err)
	assert.True(t, res.Resized)
	assert.LessOrEqual(t, got.total, uint64(est))
	assert.LessOrEqual(t, est, DefaultBudgetBytes)
	t.Logf("admitted: estimate %.1f MiB, allocated %.1f MiB", float64(est)/mib, float64(got.total)/mib)
}

// largestAdmittedSquare finds the largest square StreamPNG of this kind whose
// estimate fits the default budget: a binary search on the header with a
// representative file length, then corrected against real files, since the
// compressed length is itself part of the estimate.
func largestAdmittedSquare(t *testing.T, colorType, depth byte) int {
	t.Helper()
	header := testsupport.StreamPNG(t, 5000, 5000, colorType, depth, false)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(header))
	require.NoError(t, err)
	lo, hi := 1, 7071
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cfg.Width, cfg.Height = mid, mid
		if estimateBytes(format, cfg, header, storeMaxDim) <= DefaultBudgetBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	fits := func(side int) bool {
		return estimateFor(t, testsupport.StreamPNG(t, side, side, colorType, depth, false), storeMaxDim) <= DefaultBudgetBytes
	}
	for !fits(lo) {
		lo--
	}
	for fits(lo + 1) {
		lo++
	}
	return lo
}

// TestBudget_TwentyParallelOptimizationsNeverExceedIt is one user's whole
// hourly image quota arriving at once (the quota is a window, so it can).
// Every request must complete, and the bytes charged at any instant must stay
// within the budget — which on the old code was nothing at all: twenty of these
// decoded at once.
func TestBudget_TwentyParallelOptimizationsNeverExceedIt(t *testing.T) {
	const n = 20
	data := testsupport.StreamPNG(t, 3000, 2000, testsupport.PNGRGB, 8, false)
	est := estimateFor(t, data, storeMaxDim)
	// A long wait: this test is about the ceiling, not about refusing.
	b := swapBudget(t, DefaultBudgetBytes, time.Minute)

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, n)
	got := measure(func() {
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = OptimizeForStore(context.Background(), data)
			}()
		}
		close(start)
		wg.Wait()
	})
	for i, err := range errs {
		require.NoError(t, err, "request %d", i)
	}
	assert.LessOrEqual(t, b.peak.Load(), b.total, "charged bytes exceeded the budget")
	require.GreaterOrEqual(t, b.total/est, int64(3), "fixture must leave room for several at once")
	assert.GreaterOrEqual(t, b.peak.Load(), 2*est, "the budget should still run several decodes at once")
	assert.Zero(t, b.inUse.Load(), "every holder must release")
	// The heap, not only the ledger: garbage from released decodes is
	// collected before the room is handed on (budget.acquire's release), so
	// the sampled heap stays within the budget over the idle baseline. 32 MiB
	// of slack covers the sampler missing a collection by a few milliseconds.
	assert.LessOrEqual(t, got.peakInuse, uint64(b.total)+got.baseInuse+32*mib,
		"heap in use outgrew the budget: released frames are not being collected before reuse")
	t.Logf("%d parallel 3000x2000 8-bit PNGs: estimate %.1f MiB each (%d fit at once), peak charged %.1f MiB of %d MiB, peak HeapInuse %.1f MiB, allocated %.1f MiB in total",
		n, float64(est)/mib, b.total/est, float64(b.peak.Load())/mib, b.total/mib, float64(got.peakInuse)/mib, float64(got.total)/mib)
}

// TestBudget_UncontendedDecodesDoNotForceACollectionEach: one decode at a time
// never needs the heap cleaned for it — the room it is about to use is far
// larger than what the previous one left behind — so forcing a GC cycle at
// every release (the first version of this budget) only paid a full mark of
// the server's live heap per image: 40 forced cycles for 40 images, measured
// at 7.3 s of GC CPU with a 123 MiB live heap. A cycle is forced only once
// uncollected releases would crowd the room an admission needs.
func TestBudget_UncontendedDecodesDoNotForceACollectionEach(t *testing.T) {
	const n = 12
	data := testsupport.StreamPNG(t, 3000, 2000, testsupport.PNGRGB, 8, false)
	b := swapBudget(t, DefaultBudgetBytes, time.Minute)
	est := estimateFor(t, data, storeMaxDim)
	require.GreaterOrEqual(t, est, b.total/8, "each reservation must be one the old policy collected after")

	forced := func() uint64 {
		s := []metrics.Sample{{Name: "/gc/cycles/forced:gc-cycles"}}
		metrics.Read(s)
		return s[0].Value.Uint64()
	}
	runtime.GC()
	before := forced()
	for range n {
		_, err := OptimizeForStore(context.Background(), data)
		require.NoError(t, err)
	}
	got := forced() - before
	// At most one forced cycle per total/est releases: the ledger fills with
	// ~est per image and is cleaned only when the next one would not fit.
	assert.LessOrEqual(t, got, uint64(n/int(b.total/est)), "forced %d collections for %d sequential decodes", got, n)
	assert.Zero(t, b.inUse.Load())
	t.Logf("%d sequential decodes of %.1f MiB: %d forced GC cycles", n, float64(est)/mib, got)
}

// TestBudget_AdmissionCollectsOnlyWhenReleasedBytesCrowdTheRoom drives the
// ledger with the runtime's cycle counter frozen (no natural GC "helps") and
// counts the forced collections it asks for.
func TestBudget_AdmissionCollectsOnlyWhenReleasedBytesCrowdTheRoom(t *testing.T) {
	b := swapBudget(t, 100*mib, time.Second)
	var cycles uint64 = 10
	gcs := 0
	prevGC, prevCycles := forceGC, completedGCCycles
	forceGC = func() { gcs++; cycles++ }
	completedGCCycles = func() uint64 { return cycles }
	t.Cleanup(func() { forceGC, completedGCCycles = prevGC, prevCycles })

	hold := func(n int64) func() {
		r, err := b.acquire(context.Background(), n)
		require.NoError(t, err)
		return r
	}
	hold(40 * mib)()
	hold(40 * mib)() // 40 uncollected + 40 = 80 ≤ 100: clean enough
	assert.Zero(t, gcs)
	r := hold(40 * mib) // 80 uncollected + 40 > 100: collect first
	assert.Equal(t, 1, gcs)
	assert.Empty(t, b.garbage, "a forced cycle clears everything released before it")
	r()
	cycles++           // one cycle completes on its own
	r = hold(30 * mib) // 40 uncollected + 30: no
	assert.Equal(t, 1, gcs)
	r()
	assert.Len(t, b.garbage, 2, "runs released in different cycles stay apart")

	// Two cycles completing on their own after a release reclaim it: the
	// first may have marked the frame while it was still referenced.
	r = hold(90 * mib)
	assert.Equal(t, 2, gcs, "one natural cycle is not proof: 70 MiB still counts against 10 MiB of room")
	r()
	cycles += 2
	hold(90 * mib)()
	assert.Equal(t, 2, gcs, "two natural cycles after the release are")
	assert.Zero(t, b.inUse.Load())
}

// TestBudget_ExcessGetsBusyAfterABoundedWait: with the budget full, every
// caller waits at most the bounded interval and gets ErrBusy, which the HTTP
// layer turns into 503 + Retry-After; once room frees, the same image passes.
func TestBudget_ExcessGetsBusyAfterABoundedWait(t *testing.T) {
	const wait = 80 * time.Millisecond
	b := swapBudget(t, 64*mib, wait)
	release, err := b.acquire(context.Background(), b.total)
	require.NoError(t, err)

	data := encodePNG(t, makeGradient(1600, 1200, false))
	var wg sync.WaitGroup
	errs := make([]error, 5)
	began := time.Now()
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = AdmitBytes(context.Background(), data, 5<<20)
		}()
	}
	wg.Wait()
	elapsed := time.Since(began)
	for _, err := range errs {
		require.ErrorIs(t, err, ErrBusy)
		assert.False(t, errors.Is(err, ErrTooLarge), "busy is not the image's fault")
		status, code, _ := AdmitHTTP(err)
		assert.Equal(t, http.StatusServiceUnavailable, status)
		assert.Equal(t, "image_busy", code)
	}
	assert.GreaterOrEqual(t, elapsed, wait)
	assert.Less(t, elapsed, 2*time.Second, "the wait must be bounded")

	rec := httptest.NewRecorder()
	SetRetryAfter(rec, errs[0])
	assert.Equal(t, "2", rec.Header().Get("Retry-After"))
	rec = httptest.NewRecorder()
	SetRetryAfter(rec, ErrTooLarge)
	assert.Empty(t, rec.Header().Get("Retry-After"), "only a busy budget asks the client to retry")

	release()
	release() // idempotent: a double release must not inflate the budget
	_, err = AdmitBytes(context.Background(), data, 5<<20)
	require.NoError(t, err)
	assert.Zero(t, b.inUse.Load())
}

// TestBudget_CallerCancellationIsNotBusy: a client that hangs up while queued
// gets its own context error, so logs and the restore path can tell "gone"
// from "server full".
func TestBudget_CallerCancellationIsNotBusy(t *testing.T) {
	b := swapBudget(t, 64*mib, time.Minute)
	release, err := b.acquire(context.Background(), b.total)
	require.NoError(t, err)
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	_, err = Optimize(ctx, encodePNG(t, makeGradient(64, 64, false)), Options{MaxDim: 1024})
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, errors.Is(err, ErrBusy))
}

// TestBudget_ImageLargerThanTheWholeBudgetNeverWaits: an estimate above the
// total can never be admitted, so it is ErrTooLarge at once — even with the
// budget full and a long wait configured, where blocking would be the bug.
func TestBudget_ImageLargerThanTheWholeBudgetNeverWaits(t *testing.T) {
	b := swapBudget(t, MinBudgetBytes, time.Minute)
	release, err := b.acquire(context.Background(), b.total)
	require.NoError(t, err)
	defer release()

	data := testsupport.StreamPNG(t, 3000, 3000, testsupport.PNGRGB, 16, false) // ~110 MiB estimate
	began := time.Now()
	_, err = OptimizeForStore(context.Background(), data)
	require.ErrorIs(t, err, ErrTooLarge)
	assert.Less(t, time.Since(began), time.Second)
}

func TestSetBudget_FloorsAtTheMinimum(t *testing.T) {
	prev := current.Load()
	t.Cleanup(func() { current.Store(prev) })

	SetBudget(1)
	assert.Equal(t, MinBudgetBytes, BudgetBytes())
	SetBudget(512 * mib)
	assert.Equal(t, int64(512*mib), BudgetBytes())
}

func TestHoldBudgetForTest_HoldsTheInstalledBudget(t *testing.T) {
	b := swapBudget(t, 64*mib, 10*time.Millisecond)
	release, err := HoldBudgetForTest(context.Background(), b.total)
	require.NoError(t, err)
	assert.Equal(t, b.total, b.inUse.Load())
	release()
	assert.Zero(t, b.inUse.Load())
}

func TestJPEGProgressive_ReadsTheFirstSOF(t *testing.T) {
	app0 := []byte{0xFF, 0xE0, 0x00, 0x04, 'J', 'F'}
	sof := func(m byte) []byte { return []byte{0xFF, m, 0x00, 0x02} }
	cat := func(parts ...[]byte) []byte { return bytes.Join(append([][]byte{{0xFF, 0xD8}}, parts...), nil) }

	assert.False(t, jpegProgressive(cat(app0, sof(0xC0))), "baseline")
	assert.False(t, jpegProgressive(cat(sof(0xC1))), "extended sequential")
	assert.True(t, jpegProgressive(cat(app0, sof(0xC2))), "progressive")
	assert.True(t, jpegProgressive(cat([]byte{0xFF, 0xFF}, sof(0xC2))), "fill bytes before a marker")
	assert.False(t, jpegProgressive(cat([]byte{0xFF, 0xC4, 0x00, 0x02}, sof(0xC0))), "DHT is not a SOF")
	assert.True(t, jpegProgressive(cat([]byte{0xFF, 0xDA, 0x00, 0x02})), "SOS before SOF is malformed: assume the worst")
	assert.True(t, jpegProgressive(cat(app0)), "truncated before SOF: assume the worst")
	assert.True(t, jpegProgressive(cat([]byte{0x00})), "garbage: assume the worst")
	assert.False(t, jpegProgressive(cat([]byte{0xFF, 0xD0}, sof(0xC0))), "standalone markers carry no length")
	assert.True(t, jpegProgressive(cat([]byte{0xFF, 0xE1})), "marker cut before its length: assume the worst")
	assert.False(t, jpegProgressive(encodeJPEG(t, makeGradient(16, 16, false), 80)), "the standard encoder writes baseline")
}

func TestPNGInterlaced_ReadsTheIHDRByte(t *testing.T) {
	assert.False(t, pngInterlaced(testsupport.StreamPNG(t, 8, 8, testsupport.PNGRGB, 8, false)))
	assert.True(t, pngInterlaced(testsupport.StreamPNG(t, 8, 8, testsupport.PNGRGB, 8, true)))
	assert.True(t, pngInterlaced([]byte("\x89PNG")), "short input: assume the worst")
}

func TestDecodeBytes_ConservativeFallbacks(t *testing.T) {
	assert.Equal(t, int64(8), decodeBytes("bmp", color.RGBAModel, 1, 1, nil), "unknown format: 8 B/px")
	assert.Equal(t, int64(8), pngBytesPerPixel(color.AlphaModel), "unknown PNG model: 8 B/px")
	// JPEG frames come in whole MCUs: a 1-pixel-tall JPEG costs 32 rows.
	assert.Equal(t, int64(32*32*3), decodeBytes("jpeg", color.YCbCrModel, 1, 1, []byte{0xFF, 0xD8, 0xFF, 0xC0, 0, 2}))
	assert.Equal(t, int64(32*32*(8+16)), decodeBytes("jpeg", color.CMYKModel, 1, 1, nil), "CMYK, progressive")
	assert.Equal(t, int64(32*32*(7)), decodeBytes("jpeg", color.RGBAModel, 1, 1, []byte{0xFF, 0xD8, 0xFF, 0xC0, 0, 2}))
	assert.Equal(t, int64(32*32*(1+4)), decodeBytes("jpeg", color.GrayModel, 1, 1, nil))
	riff := func(chunks ...string) []byte { // empty-bodied chunks after a RIFF/WEBP header
		out := []byte("RIFF\x00\x00\x00\x00WEBP")
		for _, c := range chunks {
			out = append(out, c...)
			out = append(out, 0, 0, 0, 0)
		}
		return out
	}
	assert.Equal(t, int64(16*16*2), decodeBytes("webp", color.YCbCrModel, 1, 1, riff("VP8 ")))
	assert.Equal(t, int64(16*16*2), decodeBytes("webp", color.YCbCrModel, 1, 1, riff("VP8X", "ICCP", "VP8 ")))
	assert.Equal(t, int64(16*16*12), decodeBytes("webp", color.NYCbCrAModel, 1, 1, riff("VP8X", "ALPH", "VP8 ")))
	// An empty VP8L chunk cannot be followed: the worst its bitstream allows.
	assert.Equal(t, vp8lWorstBytes(1, 1), decodeBytes("webp", color.NRGBAModel, 1, 1, riff("VP8L")))
	// The header's model does not choose the cost; the bitstream does.
	assert.Equal(t, vp8lWorstBytes(1, 1), decodeBytes("webp", color.YCbCrModel, 1, 1, riff("VP8X", "VP8L")))
	assert.Equal(t, int64(16*16*12), decodeBytes("webp", color.YCbCrModel, 1, 1, nil), "unreadable chunk list: the larger of both")
}

func TestWebPImageChunk_FollowsTheChunkList(t *testing.T) {
	hdr := []byte("RIFF\x00\x00\x00\x00WEBP")
	chunk := func(id string, body ...byte) []byte {
		out := append([]byte(id), byte(len(body)), 0, 0, 0)
		out = append(out, body...)
		if len(body)%2 == 1 {
			out = append(out, 0) // RIFF padding
		}
		return out
	}
	cat := func(parts ...[]byte) []byte { return bytes.Join(append([][]byte{hdr}, parts...), nil) }

	assert.Equal(t, "VP8L", webpChunksOf(cat(chunk("VP8X", make([]byte, 10)...), chunk("EXIF", 1, 2, 3), chunk("VP8L", 0x2f))).image, "odd chunk padded")
	assert.Equal(t, "VP8 ", webpChunksOf(cat(chunk("VP8X", make([]byte, 10)...), chunk("VP8 ", 0))).image)
	assert.Empty(t, webpChunksOf(cat(chunk("VP8X", make([]byte, 10)...))).image, "no image chunk")
	assert.Empty(t, webpChunksOf(cat([]byte("ICCP\xff\xff\x00\x00"))).image, "chunk longer than the file")
	assert.Empty(t, webpChunksOf(hdr[:6]).image, "truncated header")
}

func TestPNGTRNSBeforeIDAT_WalksOnlyTheHeaderChunks(t *testing.T) {
	for _, ct := range []byte{testsupport.PNGGray, testsupport.PNGRGB} {
		assert.False(t, pngTRNSBeforeIDAT(testsupport.StreamPNG(t, 8, 8, ct, 8, false)))
		assert.True(t, pngTRNSBeforeIDAT(testsupport.StreamPNGTransparent(t, 8, 8, ct, 16, false)))
	}
	opaque := testsupport.StreamPNG(t, 8, 8, testsupport.PNGGray, 8, false)
	assert.True(t, pngTRNSBeforeIDAT(opaque[:40]), "cut inside the IDAT header: assume the worst")
	bogus := append([]byte(nil), opaque...)
	binary.BigEndian.PutUint32(bogus[8:12], 0xFFFFFFF0) // IHDR length past the end
	assert.True(t, pngTRNSBeforeIDAT(bogus))

	// Only grey and truecolour change model; the rest pass through untouched.
	trns := testsupport.StreamPNGTransparent(t, 8, 8, testsupport.PNGGray, 8, false)
	assert.Equal(t, color.NRGBAModel, pngDecodedModel(color.GrayModel, trns))
	assert.Equal(t, color.NRGBA64Model, pngDecodedModel(color.Gray16Model, trns))
	assert.Equal(t, color.NRGBAModel, pngDecodedModel(color.RGBAModel, trns))
	assert.Equal(t, color.NRGBA64Model, pngDecodedModel(color.RGBA64Model, trns))
	assert.Equal(t, color.NRGBA64Model, pngDecodedModel(color.NRGBA64Model, trns))
	assert.Equal(t, color.Gray16Model, pngDecodedModel(color.Gray16Model, opaque))
}

func TestPrescaleFactor(t *testing.T) {
	assert.Equal(t, 1, prescaleFactor(2047, 100, 1024), "under 2x: CatmullRom alone")
	assert.Equal(t, 2, prescaleFactor(2048, 100, 1024))
	assert.Equal(t, 6, prescaleFactor(7071, 7071, 1024), "pre-shrunk long side stays ≥ maxDim")
	assert.Equal(t, 1, prescaleFactor(9000, 9000, 0))
}

func TestBoxShrink_AveragesWholeAndPartialBlocks(t *testing.T) {
	src := image.NewNRGBA(image.Rect(10, 10, 15, 13)) // 5x3, offset origin
	for y := 10; y < 13; y++ {
		for x := 10; x < 15; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(40 * (x - 10)), G: 100, B: 0, A: 255})
		}
	}
	src.SetNRGBA(14, 12, color.NRGBA{}) // one transparent pixel in the corner block

	out := boxShrink(src, 2)
	require.Equal(t, image.Rect(0, 0, 3, 2), out.Bounds())
	// Block (0,0): x 0..1, y 0..1 → R mean (0+40)/2.
	assert.Equal(t, color.RGBA{R: 20, G: 100, B: 0, A: 255}, out.RGBAAt(0, 0))
	// Block (2,0) is a 1×2 column at x=4.
	assert.Equal(t, color.RGBA{R: 160, G: 100, B: 0, A: 255}, out.RGBAAt(2, 0))
	// Block (2,1) is the single transparent pixel: premultiplied, so it stays
	// transparent instead of averaging into a dark fringe.
	assert.Equal(t, color.RGBA{}, out.RGBAAt(2, 1))
	// Block (1,1) is a 2×1 row at y=2.
	assert.Equal(t, color.RGBA{R: 100, G: 100, B: 0, A: 255}, out.RGBAAt(1, 1))
}
