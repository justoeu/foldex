package preview

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"foldex/internal/imageopt"
	"foldex/internal/links"
	"foldex/internal/ports"
	"foldex/internal/testsupport"
)

type fakeScreenshotter struct {
	calls   int
	lastURL string
	payload []byte
	err     error
}

func (f *fakeScreenshotter) Capture(_ context.Context, pageURL string) ([]byte, error) {
	f.calls++
	f.lastURL = pageURL
	return f.payload, f.err
}

type storedUpload struct {
	key, ct string
	data    []byte
}

type fakeUploader struct {
	calls int
	last  struct {
		key, ct string
		data    []byte
	}
	uploads             []storedUpload
	deleted             []string
	deleteContextErrors []error
	err                 error
}

type fakePreviewRepo struct {
	work          links.PreviewWork
	pending       []links.PreviewWork
	nextUpdatedAt time.Time
	getCalls      int
	getErr        error
	getFailFrom   int
	updates       []fakePreviewCAS
	patches       []links.PreviewPatch
	publications  []fakePreviewPublication
	finishes      []fakePreviewCAS
	remoteLimits  []int
	rejectUpdate  bool
}

type fakePreviewCAS struct {
	id         int64
	updatedAt  time.Time
	generation int64
	status     links.PreviewStatus
}

type fakePreviewPublication struct {
	fakePreviewCAS
	imageURL string
}

func (f *fakePreviewRepo) SystemGetPreview(context.Context, int64) (links.PreviewWork, error) {
	f.getCalls++
	if f.getErr != nil && (f.getFailFrom == 0 || f.getCalls >= f.getFailFrom) {
		return links.PreviewWork{}, f.getErr
	}
	return f.work, nil
}

func (f *fakePreviewRepo) SystemUpdatePreviewIfUnchanged(_ context.Context, id int64, updatedAt time.Time, generation int64, status links.PreviewStatus, patch links.PreviewPatch) (bool, error) {
	f.updates = append(f.updates, fakePreviewCAS{id: id, updatedAt: updatedAt, generation: generation, status: status})
	f.patches = append(f.patches, patch)
	if f.rejectUpdate || !f.matchesPendingCAS(id, updatedAt, generation) {
		return false, nil
	}
	f.work.PreviewStatus = status
	f.work.OGImageURL = applyPreviewColumn(f.work.OGImageURL, patch.OGImage, true)
	f.work.FaviconURL = applyPreviewColumn(f.work.FaviconURL, patch.Favicon, false)
	if !f.nextUpdatedAt.IsZero() {
		f.work.UpdatedAt = f.nextUpdatedAt
	}
	return true, nil
}

func applyPreviewColumn(existing, next *string, manualWins bool) *string {
	local := func(v *string) bool { return v != nil && strings.HasPrefix(*v, "/api/files/") }
	if manualWins && local(existing) {
		return existing
	}
	if next != nil && strings.HasPrefix(*next, "/api/files/") {
		value := *next
		return &value
	}
	if local(existing) {
		return existing
	}
	return nil
}

func (f *fakePreviewRepo) SystemRecordPreviewFetchFailure(_ context.Context, id int64, updatedAt time.Time, generation int64, _ string) (bool, error) {
	f.updates = append(f.updates, fakePreviewCAS{id: id, updatedAt: updatedAt, generation: generation, status: links.StatusFailed})
	if f.rejectUpdate || !f.matchesPendingCAS(id, updatedAt, generation) {
		return false, nil
	}
	f.work.PreviewStatus = links.StatusFailed
	return true, nil
}

func (f *fakePreviewRepo) SystemUpdateOGImage(_ context.Context, id int64, imageURL string, updatedAt time.Time, generation int64) (bool, error) {
	f.publications = append(f.publications, fakePreviewPublication{
		fakePreviewCAS: fakePreviewCAS{id: id, updatedAt: updatedAt, generation: generation},
		imageURL:       imageURL,
	})
	if !f.matchesPendingCAS(id, updatedAt, generation) || (f.work.OGImageURL != nil && *f.work.OGImageURL != "") {
		return false, nil
	}
	f.work.OGImageURL = &imageURL
	f.work.PreviewStatus = links.StatusOK
	return true, nil
}

func (f *fakePreviewRepo) SystemFinishScreenshotFallback(_ context.Context, id int64, updatedAt time.Time, generation int64) (bool, error) {
	f.finishes = append(f.finishes, fakePreviewCAS{id: id, updatedAt: updatedAt, generation: generation, status: links.StatusOK})
	if !f.matchesPendingCAS(id, updatedAt, generation) || (f.work.OGImageURL != nil && *f.work.OGImageURL != "") {
		return false, nil
	}
	f.work.PreviewStatus = links.StatusOK
	return true, nil
}

func (f *fakePreviewRepo) SystemPendingPreviews(context.Context, int) ([]links.PreviewWork, error) {
	return f.pending, nil
}

func (f *fakePreviewRepo) SystemPendRemotePreviews(_ context.Context, limit int) error {
	f.remoteLimits = append(f.remoteLimits, limit)
	return nil
}

func (f *fakePreviewRepo) matchesPendingCAS(id int64, updatedAt time.Time, generation int64) bool {
	return f.work.ID == id && f.work.UpdatedAt.Equal(updatedAt) &&
		f.work.Generation == generation && f.work.PreviewStatus == links.StatusPending
}

func (f *fakeUploader) Upload(_ context.Context, key string, data []byte, ct string) error {
	f.calls++
	f.last.key, f.last.data, f.last.ct = key, data, ct
	copied := append([]byte(nil), data...)
	f.uploads = append(f.uploads, storedUpload{key: key, ct: ct, data: copied})
	return f.err
}

func (f *fakeUploader) DeleteObject(ctx context.Context, key string) error {
	f.deleted = append(f.deleted, key)
	f.deleteContextErrors = append(f.deleteContextErrors, ctx.Err())
	return nil
}

// These unit tests exercise the worker's branching that does not require a
// real database — channel-full Enqueue path and concurrency clamping.

func TestPreviewDoesNotReexportQueueSentinels(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "worker.go", nil, 0)
	require.NoError(t, err)
	var aliases []string
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for _, name := range spec.Names {
			if name.Name == "ErrQueueFull" || name.Name == "ErrStopped" {
				aliases = append(aliases, name.Name)
			}
		}
		return true
	})
	require.Empty(t, aliases, "preview must use ports.ErrQueueFull / ports.ErrStopped directly")
}

func TestNewWorker_ClampsZeroConcurrency(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 0, time.Second, logger)
	assert.Equal(t, 1, w.concurrent, "concurrency below 1 must be clamped")
}

func TestNewWorker_ClampsHighConcurrency(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 100_000, time.Second, logger)
	assert.Equal(t, 8, w.concurrent)
}

func TestNewWorker_QueueAllowsAtMostOneWaitingWave(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, requested := range []int{0, 1, 3, 100_000} {
		w := NewWorker(nil, requested, time.Second, logger)
		assert.Equal(t, w.concurrent, cap(w.jobs), "requested concurrency %d", requested)
	}
}

func TestWithScreenshotFallback_NilArgsIsNoop(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)

	w.WithScreenshotFallback(nil, &fakeUploader{})
	assert.Nil(t, w.screenshotter, "nil screenshotter must keep fallback disabled")
	assert.Nil(t, w.uploader)

	w.WithScreenshotFallback(&fakeScreenshotter{}, nil)
	assert.Nil(t, w.screenshotter)
	assert.Nil(t, w.uploader, "nil uploader must keep fallback disabled")

	sc := &fakeScreenshotter{}
	up := &fakeUploader{}
	w.WithScreenshotFallback(sc, up)
	assert.NotNil(t, w.screenshotter, "non-nil pair must enable fallback")
	assert.NotNil(t, w.uploader)
}

func TestProcess_GetPreviewErrorAfterPendingWriteReleasesStatus(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head><title>plain</title></head></html>`)
	}))
	t.Cleanup(target.Close)

	const linkID int64 = 77
	claimAt := time.Date(2026, time.August, 16, 15, 0, 0, 0, time.UTC)
	repo := &fakePreviewRepo{
		work: links.PreviewWork{
			ID: linkID, URL: target.URL, PreviewStatus: links.StatusPending,
			UpdatedAt: claimAt, Generation: 4,
		},
		getErr:      errors.New("lookup failed"),
		getFailFrom: 2,
	}
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	w.screenshotURLPolicy = func(context.Context, string) bool { return true }
	w.WithScreenshotFallback(&fakeScreenshotter{payload: workerTestPNG(t)}, &fakeUploader{})

	w.process(context.Background(), previewJob{id: linkID})

	assert.Equal(t, links.StatusOK, repo.work.PreviewStatus, "GetPreview error must not leave the card on capturando…")
	require.Len(t, repo.finishes, 1)
	assert.Empty(t, repo.publications)
}

func TestMaybeScreenshot_DoesNothingWhenFallbackDisabled(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	followup, finishAt := w.maybeScreenshot(context.Background(), 1, "http://example.com", 1, time.Time{})
	assert.Equal(t, screenshotFinished, followup)
	assert.True(t, finishAt.IsZero())
}

func TestWorker_ScreenshotFallbackPersistsOptimizedPublicCapture(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head><title>plain</title></head></html>`)
	}))
	t.Cleanup(target.Close)

	const linkID int64 = 42
	claimAt := time.Date(2026, time.August, 16, 12, 0, 0, 0, time.UTC)
	captureAt := claimAt.Add(time.Second)
	repo := &fakePreviewRepo{
		work: links.PreviewWork{
			ID: linkID, URL: target.URL, PreviewStatus: links.StatusPending,
			UpdatedAt: claimAt, Generation: 7,
		},
		nextUpdatedAt: captureAt,
	}
	source := workerTestPNG(t)
	expected, err := imageopt.Optimize(source, imageopt.Options{MaxDim: screenshotMaxDim, Quality: screenshotQuality})
	require.NoError(t, err)
	require.True(t, expected.Reencoded, "PNG fixture must take the optimization path")
	require.Equal(t, "image/jpeg", expected.ContentType)
	shot := &fakeScreenshotter{payload: source}
	uploader := &fakeUploader{}
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	w.screenshotURLPolicy = func(context.Context, string) bool { return true }
	w.WithScreenshotFallback(shot, uploader)

	w.process(context.Background(), previewJob{id: linkID})

	require.Equal(t, 1, shot.calls)
	assert.Equal(t, target.URL, shot.lastURL)
	require.Equal(t, 1, uploader.calls)
	assert.Equal(t, expected.Data, uploader.last.data)
	assert.Equal(t, expected.ContentType, uploader.last.ct)
	assert.Regexp(t, `^screenshots/42\.[0-9a-f-]{36}\.jpg$`, uploader.last.key)
	assert.Equal(t, []string{
		"screenshots/42.png",
		"screenshots/42.jpg",
		"screenshots/42.gif",
		"screenshots/42.webp",
	}, uploader.deleted)
	assert.NotContains(t, uploader.deleted, uploader.last.key)

	require.Len(t, repo.updates, 1)
	assert.Equal(t, fakePreviewCAS{id: linkID, updatedAt: claimAt, generation: 7, status: links.StatusPending}, repo.updates[0])
	require.Len(t, repo.publications, 1)
	publication := repo.publications[0]
	assert.Equal(t, linkID, publication.id)
	assert.Equal(t, captureAt, publication.updatedAt)
	assert.Equal(t, int64(7), publication.generation)
	assert.Equal(t, "/api/files/"+uploader.last.key, publication.imageURL)
	assert.Empty(t, repo.finishes, "successful publication must converge in the image CAS")
	require.NotNil(t, repo.work.OGImageURL)
	assert.Equal(t, publication.imageURL, *repo.work.OGImageURL)
	assert.Equal(t, links.StatusOK, repo.work.PreviewStatus)
}

func TestWorker_ScreenshotFallbackRejectsDecodeBombWithoutPublication(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head><title>plain</title></head></html>`)
	}))
	t.Cleanup(target.Close)

	const linkID int64 = 43
	claimAt := time.Date(2026, time.August, 16, 13, 0, 0, 0, time.UTC)
	captureAt := claimAt.Add(time.Second)
	repo := &fakePreviewRepo{
		work: links.PreviewWork{
			ID: linkID, URL: target.URL, PreviewStatus: links.StatusPending,
			UpdatedAt: claimAt, Generation: 8,
		},
		nextUpdatedAt: captureAt,
	}
	bomb := testsupport.BombPNG(t)
	_, err := imageopt.Optimize(bomb, imageopt.Options{MaxDim: screenshotMaxDim, Quality: screenshotQuality})
	require.ErrorIs(t, err, imageopt.ErrTooLarge)
	shot := &fakeScreenshotter{payload: bomb}
	uploader := &fakeUploader{}
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	w.screenshotURLPolicy = func(context.Context, string) bool { return true }
	w.WithScreenshotFallback(shot, uploader)

	w.process(context.Background(), previewJob{id: linkID})

	require.Equal(t, 1, shot.calls)
	assert.Equal(t, target.URL, shot.lastURL)
	assert.Zero(t, uploader.calls, "decode bombs must not fall back to raw PNG upload")
	assert.Empty(t, uploader.last.data)
	assert.Empty(t, uploader.last.key)
	assert.Empty(t, uploader.deleted)
	assert.Empty(t, repo.publications)
	require.Len(t, repo.finishes, 1)
	assert.Equal(t, fakePreviewCAS{id: linkID, updatedAt: captureAt, generation: 8, status: links.StatusOK}, repo.finishes[0])
	assert.Nil(t, repo.work.OGImageURL)
	assert.Equal(t, links.StatusOK, repo.work.PreviewStatus)
}

func TestWorker_StoresRemoteCoverAndFaviconAsLocalFiles(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	png := workerTestPNG(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.png", "/favicon.ico":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head>
				<title>Mirrored</title>
				<meta property="og:image" content="/cover.png">
				<link rel="icon" href="/favicon.ico">
			</head></html>`)
		}
	}))
	t.Cleanup(srv.Close)

	const linkID int64 = 42
	claimAt := time.Date(2026, time.September, 25, 12, 0, 0, 0, time.UTC)
	repo := &fakePreviewRepo{
		work: links.PreviewWork{
			ID: linkID, URL: srv.URL, PreviewStatus: links.StatusPending,
			UpdatedAt: claimAt, Generation: 3,
		},
	}
	uploader := &fakeUploader{}
	shot := &fakeScreenshotter{payload: png}
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	trustPreviewTestServer(t, w, srv)
	w.screenshotURLPolicy = func(context.Context, string) bool { return true }
	w.WithScreenshotFallback(shot, uploader)

	w.process(context.Background(), previewJob{id: linkID})

	require.NotEmpty(t, repo.patches)
	patch := repo.patches[len(repo.patches)-1]
	require.NotNil(t, patch.OGImage)
	require.NotNil(t, patch.Favicon)
	assert.Regexp(t, `^/api/files/images/42\.[0-9a-f-]{36}\.jpg$`, *patch.OGImage)
	assert.Regexp(t, `^/api/files/favicons/42\.[0-9a-f-]{36}\.jpg$`, *patch.Favicon)
	assert.NotEqual(t, srv.URL+"/cover.png", *patch.OGImage)
	assert.NotEqual(t, srv.URL+"/favicon.ico", *patch.Favicon)
	assert.NotRegexp(t, `^https?://`, *patch.OGImage)
	assert.NotRegexp(t, `^https?://`, *patch.Favicon)
	require.NotNil(t, repo.work.OGImageURL)
	assert.Equal(t, *patch.OGImage, *repo.work.OGImageURL)
	assert.Zero(t, shot.calls, "a stored cover must not fall through to a screenshot")

	var imageKey, faviconKey string
	for _, upload := range uploader.uploads {
		if len(upload.key) >= 7 && upload.key[:7] == "images/" {
			imageKey = upload.key
		}
		if len(upload.key) >= 9 && upload.key[:9] == "favicons/" {
			faviconKey = upload.key
		}
		assert.Equal(t, "image/jpeg", upload.ct)
	}
	assert.Regexp(t, `^images/42\.[0-9a-f-]{36}\.jpg$`, imageKey)
	assert.Regexp(t, `^favicons/42\.[0-9a-f-]{36}\.jpg$`, faviconKey)
	assert.Equal(t, "/api/files/"+imageKey, *patch.OGImage)
	assert.Equal(t, "/api/files/"+faviconKey, *patch.Favicon)
}

func TestWorker_UndecodableCoverFallsThroughToScreenshotAndClearsFavicon(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	png := workerTestPNG(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.png", "/favicon.ico":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("not-an-image"))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head>
				<title>Broken images</title>
				<meta property="og:image" content="/cover.png">
				<link rel="icon" href="/favicon.ico">
			</head></html>`)
		}
	}))
	t.Cleanup(srv.Close)

	const linkID int64 = 44
	claimAt := time.Date(2026, time.September, 25, 13, 0, 0, 0, time.UTC)
	captureAt := claimAt.Add(time.Second)
	repo := &fakePreviewRepo{
		work: links.PreviewWork{
			ID: linkID, URL: srv.URL, PreviewStatus: links.StatusPending,
			UpdatedAt: claimAt, Generation: 5,
		},
		nextUpdatedAt: captureAt,
	}
	uploader := &fakeUploader{}
	shot := &fakeScreenshotter{payload: png}
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	trustPreviewTestServer(t, w, srv)
	w.screenshotURLPolicy = func(context.Context, string) bool { return true }
	w.WithScreenshotFallback(shot, uploader)

	w.process(context.Background(), previewJob{id: linkID})

	require.Equal(t, 1, shot.calls, "a cover that does not decode must still try the screenshot fallback")
	assert.Equal(t, srv.URL, shot.lastURL)
	require.NotEmpty(t, repo.patches)
	patch := repo.patches[0]
	if patch.OGImage != nil {
		assert.NotRegexp(t, `^https?://`, *patch.OGImage)
		assert.NotContains(t, *patch.OGImage, srv.URL)
	}
	if patch.Favicon != nil {
		assert.NotRegexp(t, `^https?://`, *patch.Favicon)
		assert.NotContains(t, *patch.Favicon, srv.URL)
	}
	assert.Nil(t, repo.work.FaviconURL)
	require.NotNil(t, repo.work.OGImageURL)
	assert.Regexp(t, `^/api/files/screenshots/44\.[0-9a-f-]{36}\.jpg$`, *repo.work.OGImageURL)
	assert.NotContains(t, *repo.work.OGImageURL, srv.URL)
	require.Len(t, repo.publications, 1)
	assert.Equal(t, *repo.work.OGImageURL, repo.publications[0].imageURL)
	for _, upload := range uploader.uploads {
		assert.NotContains(t, upload.key, "://")
		if len(upload.key) >= 9 && upload.key[:9] == "favicons/" {
			t.Fatalf("undecodable favicon must not be stored, got %s", upload.key)
		}
	}
}

func TestWorker_UndecodableCoverSkipsScreenshotOnPrivateHost(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cover.png" || r.URL.Path == "/favicon.ico" {
			_, _ = w.Write([]byte("not-an-image"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head>
			<meta property="og:image" content="/cover.png">
			<link rel="icon" href="/favicon.ico">
		</head></html>`)
	}))
	t.Cleanup(srv.Close)

	repo := &fakePreviewRepo{work: links.PreviewWork{
		ID: 45, URL: srv.URL, PreviewStatus: links.StatusPending,
		UpdatedAt: time.Date(2026, time.September, 25, 14, 0, 0, 0, time.UTC), Generation: 1,
	}}
	shot := &fakeScreenshotter{payload: workerTestPNG(t)}
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	trustPreviewTestServer(t, w, srv)
	w.screenshotURLPolicy = func(context.Context, string) bool { return false }
	w.WithScreenshotFallback(shot, &fakeUploader{})

	w.process(context.Background(), previewJob{id: 45})

	assert.Zero(t, shot.calls)
	assert.Nil(t, repo.work.OGImageURL)
	assert.Nil(t, repo.work.FaviconURL)
	assert.Equal(t, links.StatusOK, repo.work.PreviewStatus)
}

func TestWorker_ManualCoverWinsWhileRemoteFaviconIsMirrored(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := previewImagePage(t, workerTestPNG(t))
	const linkID int64 = 42
	manual := "/api/files/images/42.manual.jpg"
	remoteFavicon := "https://cdn.example/fav.ico"
	repo := &fakePreviewRepo{work: links.PreviewWork{
		ID: linkID, URL: srv.URL, PreviewStatus: links.StatusPending,
		OGImageURL: &manual, FaviconURL: &remoteFavicon,
		UpdatedAt: time.Date(2026, time.September, 25, 15, 0, 0, 0, time.UTC), Generation: 2,
	}}
	uploader := &fakeUploader{}
	shot := &fakeScreenshotter{payload: workerTestPNG(t)}
	w := newPreviewTestWorker(t, srv, repo, shot, uploader)

	w.process(context.Background(), previewJob{id: linkID})

	assert.Zero(t, shot.calls)
	require.NotNil(t, repo.work.OGImageURL)
	assert.Equal(t, manual, *repo.work.OGImageURL)
	require.NotNil(t, repo.work.FaviconURL)
	assert.Regexp(t, `^/api/files/favicons/42\.[0-9a-f-]{36}\.jpg$`, *repo.work.FaviconURL)
	assert.NotContains(t, uploader.deleted, "images/42.manual.jpg")
	assert.NotContains(t, strings.Join(uploader.deleted, " "), "://")
	assert.NotContains(t, strings.Join(uploader.deleted, " "), "cdn.example")
}

func TestWorker_ReplacesLocalFaviconOnlyAfterPublish(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := previewImagePage(t, workerTestPNG(t))
	const linkID int64 = 42
	remoteCover := "https://cdn.example/old-cover.png"
	oldFavicon := "/api/files/favicons/42.old.jpg"
	repo := &fakePreviewRepo{work: links.PreviewWork{
		ID: linkID, URL: srv.URL, PreviewStatus: links.StatusPending,
		OGImageURL: &remoteCover, FaviconURL: &oldFavicon,
		UpdatedAt: time.Date(2026, time.September, 25, 15, 30, 0, 0, time.UTC), Generation: 2,
	}}
	uploader := &fakeUploader{}
	shot := &fakeScreenshotter{payload: workerTestPNG(t)}
	w := newPreviewTestWorker(t, srv, repo, shot, uploader)

	w.process(context.Background(), previewJob{id: linkID})

	assert.Zero(t, shot.calls)
	require.NotNil(t, repo.work.OGImageURL)
	assert.Regexp(t, `^/api/files/images/42\.[0-9a-f-]{36}\.jpg$`, *repo.work.OGImageURL)
	require.NotNil(t, repo.work.FaviconURL)
	assert.Regexp(t, `^/api/files/favicons/42\.[0-9a-f-]{36}\.jpg$`, *repo.work.FaviconURL)
	assert.NotEqual(t, oldFavicon, *repo.work.FaviconURL)
	assert.Equal(t, []string{"favicons/42.old.jpg"}, uploader.deleted)
}

func TestWorker_UnpublishedMirrorDoesNotDeletePreviousLocalFavicon(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	png := workerTestPNG(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.png", "/favicon.ico":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head>
				<meta property="og:image" content="/cover.png">
				<link rel="icon" href="/favicon.ico">
			</head></html>`)
		}
	}))
	t.Cleanup(srv.Close)

	oldFavicon := "/api/files/favicons/46.old.jpg"
	remoteCover := "https://cdn.example/old-cover.png"
	repo := &fakePreviewRepo{
		rejectUpdate: true,
		work: links.PreviewWork{
			ID: 46, URL: srv.URL, PreviewStatus: links.StatusPending,
			OGImageURL: &remoteCover, FaviconURL: &oldFavicon,
			UpdatedAt: time.Date(2026, time.September, 25, 16, 0, 0, 0, time.UTC), Generation: 2,
		},
	}
	uploader := &fakeUploader{}
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	trustPreviewTestServer(t, w, srv)
	w.uploader = uploader

	w.process(context.Background(), previewJob{id: 46})

	require.NotEmpty(t, uploader.uploads)
	for _, upload := range uploader.uploads {
		assert.Contains(t, uploader.deleted, upload.key)
	}
	assert.NotContains(t, uploader.deleted, "favicons/46.old.jpg")
	assert.NotContains(t, strings.Join(uploader.deleted, " "), "://")
	require.NotNil(t, repo.work.FaviconURL)
	assert.Equal(t, oldFavicon, *repo.work.FaviconURL)
	require.NotNil(t, repo.work.OGImageURL)
	assert.Equal(t, remoteCover, *repo.work.OGImageURL)
}

func TestShortCircuit_OnlyWhenCoverIsLocalAndFaviconIsSettled(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	localCover := "/api/files/images/9.jpg"
	localFavicon := "/api/files/favicons/9.jpg"
	remote := "https://cdn.example/a.png"
	claim := links.PreviewWork{
		ID: 9, URL: "http://127.0.0.1:1/", PreviewStatus: links.StatusPending,
		UpdatedAt: time.Date(2026, time.September, 25, 17, 0, 0, 0, time.UTC), Generation: 1,
		OGImageURL: &localCover, FaviconURL: &localFavicon,
	}
	repo := &fakePreviewRepo{work: claim}
	w := NewWorker(nil, 1, time.Second, logger)
	w.repo = repo
	w.process(context.Background(), previewJob{id: 9, work: claim, claimed: true})
	assert.Equal(t, links.StatusOK, repo.work.PreviewStatus)
	assert.Equal(t, localCover, *repo.work.OGImageURL)

	remoteWork := claim
	remoteWork.OGImageURL = &remote
	remoteWork.FaviconURL = nil
	remoteWork.PreviewStatus = links.StatusPending
	repo.work = remoteWork
	w.process(context.Background(), previewJob{id: 9, work: remoteWork, claimed: true})
	assert.Equal(t, links.StatusFailed, repo.work.PreviewStatus, "a remote cover must be fetched, not short-circuited")
}

func TestFetchFailure_KeepsExistingImageURLs(t *testing.T) {
	localCover := "/api/files/images/9.jpg"
	remoteFavicon := "https://cdn.example/icon.png"
	work := links.PreviewWork{
		ID: 9, URL: "http://127.0.0.1:1/", PreviewStatus: links.StatusPending,
		UpdatedAt:  time.Date(2026, time.September, 25, 18, 0, 0, 0, time.UTC),
		Generation: 1, OGImageURL: &localCover, FaviconURL: &remoteFavicon,
	}
	repo := &fakePreviewRepo{work: work}
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo

	w.process(context.Background(), previewJob{id: 9, work: work, claimed: true})

	assert.Equal(t, links.StatusFailed, repo.work.PreviewStatus)
	require.NotNil(t, repo.work.OGImageURL)
	require.NotNil(t, repo.work.FaviconURL)
	assert.Equal(t, localCover, *repo.work.OGImageURL)
	assert.Equal(t, remoteFavicon, *repo.work.FaviconURL)
}

func TestRequeuePending_PendsRemoteImagesOnlyWhileCapacityRemains(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := &fakePreviewRepo{}
	w := NewWorker(nil, 1, time.Second, logger)
	w.repo = repo

	w.requeuePending(context.Background())
	require.Equal(t, []int{1}, repo.remoteLimits)
	assert.LessOrEqual(t, repo.remoteLimits[0], previewRecoveryBatch)

	require.NoError(t, w.Enqueue(7))
	repo.remoteLimits = nil
	w.requeuePending(context.Background())
	assert.Empty(t, repo.remoteLimits)
}

func previewImagePage(t *testing.T, png []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.png", "/favicon.ico":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head>
				<meta property="og:image" content="/cover.png">
				<link rel="icon" href="/favicon.ico">
			</head></html>`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newPreviewTestWorker(t *testing.T, srv *httptest.Server, repo *fakePreviewRepo, shot *fakeScreenshotter, uploader *fakeUploader) *Worker {
	t.Helper()
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo
	trustPreviewTestServer(t, w, srv)
	w.screenshotURLPolicy = func(context.Context, string) bool { return true }
	w.WithScreenshotFallback(shot, uploader)
	return w
}

func trustPreviewTestServer(t *testing.T, w *Worker, srv *httptest.Server) {
	t.Helper()
	tr, ok := w.fetcher.client.Transport.(*http.Transport)
	require.True(t, ok)
	peer, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, peer.TLSClientConfig)
	tr.TLSClientConfig = peer.TLSClientConfig
}

func TestProcess_RecoveryProjectionAvoidsPerItemHydration(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	imageURL := "/api/files/images/42.jpg"
	work := links.PreviewWork{
		ID: 42, URL: "https://example.com", OGImageURL: &imageURL,
		PreviewStatus: links.StatusPending, UpdatedAt: time.Now(), Generation: 3,
	}
	repo := &fakePreviewRepo{work: work}
	w := NewWorker(nil, 1, time.Second, logger)
	w.repo = repo

	w.process(context.Background(), previewJob{id: work.ID, work: work, claimed: true})

	assert.Zero(t, repo.getCalls, "recovery claims must not issue one hydration query per queued link")
}

type refillPreviewRepo struct {
	mu            sync.Mutex
	work          map[int64]links.PreviewWork
	waveSize      int
	queries       int
	getCalls      int
	completed     int
	firstRelease  <-chan struct{}
	secondRelease <-chan struct{}
	thirdRelease  <-chan struct{}
	started       chan int64
	queryDone     chan int
	queryLimits   []int
	done          chan struct{}
}

func newRefillPreviewRepo(total, waveSize int, firstRelease, secondRelease, thirdRelease <-chan struct{}) *refillPreviewRepo {
	work := make(map[int64]links.PreviewWork, total)
	updatedAt := time.Date(2026, time.August, 16, 14, 0, 0, 0, time.UTC)
	for id := 1; id <= total; id++ {
		imageURL := "/api/files/images/1.jpg"
		work[int64(id)] = links.PreviewWork{
			ID: int64(id), URL: "https://example.com", OGImageURL: &imageURL,
			PreviewStatus: links.StatusPending, UpdatedAt: updatedAt, Generation: 1,
		}
	}
	return &refillPreviewRepo{
		work: work, waveSize: waveSize,
		firstRelease: firstRelease, secondRelease: secondRelease, thirdRelease: thirdRelease,
		started: make(chan int64, total), queryDone: make(chan int, total), done: make(chan struct{}),
	}
}

func (r *refillPreviewRepo) SystemGetPreview(context.Context, int64) (links.PreviewWork, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getCalls++
	return links.PreviewWork{}, nil
}

func (r *refillPreviewRepo) SystemUpdatePreviewIfUnchanged(_ context.Context, id int64, updatedAt time.Time, generation int64, status links.PreviewStatus, _ links.PreviewPatch) (bool, error) {
	r.started <- id
	if id <= int64(r.waveSize) {
		<-r.firstRelease
	} else if id <= int64(2*r.waveSize) {
		<-r.secondRelease
	} else {
		<-r.thirdRelease
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	work := r.work[id]
	if work.PreviewStatus != links.StatusPending || !work.UpdatedAt.Equal(updatedAt) || work.Generation != generation {
		return false, nil
	}
	work.PreviewStatus = status
	r.work[id] = work
	r.completed++
	if r.completed == len(r.work) {
		close(r.done)
	}
	return true, nil
}

func (*refillPreviewRepo) SystemRecordPreviewFetchFailure(context.Context, int64, time.Time, int64, string) (bool, error) {
	return false, nil
}

func (*refillPreviewRepo) SystemUpdateOGImage(context.Context, int64, string, time.Time, int64) (bool, error) {
	return false, nil
}

func (*refillPreviewRepo) SystemFinishScreenshotFallback(context.Context, int64, time.Time, int64) (bool, error) {
	return false, nil
}

func (*refillPreviewRepo) SystemPendRemotePreviews(context.Context, int) error {
	return nil
}

func (r *refillPreviewRepo) SystemPendingPreviews(_ context.Context, limit int) ([]links.PreviewWork, error) {
	r.mu.Lock()
	r.queries++
	r.queryLimits = append(r.queryLimits, limit)
	query := r.queries
	ids := make([]int64, 0, len(r.work))
	for id, work := range r.work {
		if work.PreviewStatus == links.StatusPending {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > limit {
		ids = ids[:limit]
	}
	previews := make([]links.PreviewWork, 0, len(ids))
	for _, id := range ids {
		previews = append(previews, r.work[id])
	}
	r.mu.Unlock()
	r.queryDone <- query
	return previews, nil
}

func TestWorker_RecoveryRefillsAfterEachQueuedWaveWithoutTicker(t *testing.T) {
	const concurrency = 2
	firstRelease := make(chan struct{})
	secondRelease := make(chan struct{})
	thirdRelease := make(chan struct{})
	var firstOnce, secondOnce, thirdOnce sync.Once
	releaseFirst := func() { firstOnce.Do(func() { close(firstRelease) }) }
	releaseSecond := func() { secondOnce.Do(func() { close(secondRelease) }) }
	releaseThird := func() { thirdOnce.Do(func() { close(thirdRelease) }) }
	repo := newRefillPreviewRepo(3*concurrency, concurrency, firstRelease, secondRelease, thirdRelease)
	w := NewWorker(nil, concurrency, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.repo = repo

	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)
	t.Cleanup(func() {
		cancel()
		releaseFirst()
		releaseSecond()
		releaseThird()
		w.Stop()
	})

	select {
	case got := <-repo.queryDone:
		assert.Equal(t, 1, got)
	case <-time.After(time.Second):
		t.Fatal("initial recovery query did not run")
	}
	started := make([]int64, 0, concurrency)
	for range concurrency {
		select {
		case got := <-repo.started:
			started = append(started, got)
		case <-time.After(time.Second):
			t.Fatal("first recovery wave did not start")
		}
	}
	assert.ElementsMatch(t, []int64{1, 2}, started)
	releaseFirst()
	started = started[:0]
	for range concurrency {
		select {
		case got := <-repo.started:
			started = append(started, got)
		case <-time.After(time.Second):
			t.Fatal("second recovery wave did not start")
		}
	}
	assert.ElementsMatch(t, []int64{3, 4}, started)
	select {
	case got := <-repo.queryDone:
		assert.Equal(t, 2, got)
	case <-time.After(time.Second):
		t.Fatal("queue drain did not trigger a recovery refill query")
	}
	releaseSecond()
	started = started[:0]
	for range concurrency {
		select {
		case got := <-repo.started:
			started = append(started, got)
		case <-time.After(time.Second):
			t.Fatal("the drain wake did not start the final recovery wave")
		}
	}
	assert.ElementsMatch(t, []int64{5, 6}, started)
	releaseThird()

	select {
	case <-repo.done:
	case <-time.After(time.Second):
		t.Fatal("pending previews were not refilled before the 45-second fallback tick")
	}
	repo.mu.Lock()
	assert.Equal(t, 3*concurrency, repo.completed)
	assert.Less(t, repo.queries, repo.completed, "recovery must query per set, not per preview")
	for _, limit := range repo.queryLimits {
		assert.LessOrEqual(t, limit, 2*concurrency, "recovery queries must track queue capacity, not the 1,000-row ceiling")
	}
	assert.Zero(t, repo.getCalls, "set-wise recovery projections must avoid per-item hydration")
	repo.mu.Unlock()
}

func workerTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.White)
	var out bytes.Buffer
	require.NoError(t, png.Encode(&out, img))
	return out.Bytes()
}

func TestWorker_RemoveFallbackObjectSurvivesCallerCancellation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	uploader := &fakeUploader{}
	w := NewWorker(nil, 1, time.Second, logger)
	w.uploader = uploader
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	w.removeFallbackObject(ctx, 42, "screenshots/42.version.jpg")

	assert.Equal(t, []string{"screenshots/42.version.jpg"}, uploader.deleted)
	assert.Equal(t, []error{nil}, uploader.deleteContextErrors)
}

func TestWorker_EnqueueDropsWhenChannelFull(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	// Saturate the channel without starting any consumers.
	capacity := cap(w.jobs)
	for i := 0; i < capacity; i++ {
		assert.NoError(t, w.Enqueue(int64(i)), "first %d sends must succeed", capacity)
	}
	// The next one must hit the `default` branch and return ErrQueueFull
	// without blocking.
	done := make(chan error, 1)
	go func() {
		done <- w.Enqueue(99999)
	}()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, ports.ErrQueueFull)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Enqueue blocked when channel was full")
	}
}

func TestWorker_QueueDrainWithoutOverflowDoesNotWakeRecovery(t *testing.T) {
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, w.Enqueue(42))
	job := <-w.jobs
	w.wakeRecoveryIfNeeded()

	select {
	case <-w.recoveryWake:
		t.Fatal("an ordinary queue drain must not trigger a recovery query")
	default:
	}
	w.finishJob(job.id)
}

func TestWorker_EnqueueDeduplicatesScheduledID(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)

	assert.NoError(t, w.Enqueue(42))
	assert.NoError(t, w.Enqueue(42))
	assert.Equal(t, 1, len(w.jobs))
	w.Stop()
}

func TestWorker_EnqueueDuringRunningJobSchedulesOneRerun(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	assert.NoError(t, w.Enqueue(42))
	<-w.jobs
	w.startJob(42)

	assert.NoError(t, w.Enqueue(42))
	assert.NoError(t, w.Enqueue(42))
	w.finishJob(42)
	assert.Equal(t, 1, len(w.jobs))
	w.Stop()
}

func TestWorker_DroppedRerunRequestsImmediateRecovery(t *testing.T) {
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, w.Enqueue(42))
	<-w.jobs
	w.startJob(42)
	require.NoError(t, w.Enqueue(42))
	require.NoError(t, w.Enqueue(99))

	w.finishJob(42)
	assert.True(t, w.recoveryNeeded.Load())
	<-w.jobs
	w.wakeRecoveryIfNeeded()
	select {
	case <-w.recoveryWake:
	case <-time.After(time.Second):
		t.Fatal("a rerun dropped from the full queue did not wake recovery after capacity returned")
	}
}

func TestWorker_RecoveryDoesNotRerunScheduledJob(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	assert.NoError(t, w.Enqueue(42))
	<-w.jobs
	w.startJob(42)

	assert.NoError(t, w.enqueueRecovered(links.PreviewWork{ID: 42}))
	w.finishJob(42)
	assert.Empty(t, w.jobs)
	w.Stop()
}

func TestWorker_ExplicitRefreshRerunsQueuedRecoveryClaim(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	assert.NoError(t, w.enqueueRecovered(links.PreviewWork{ID: 42}))
	first := <-w.jobs

	assert.NoError(t, w.Enqueue(42))
	w.startJob(first.id)
	w.finishJob(first.id)

	require.Len(t, w.jobs, 1)
	rerun := <-w.jobs
	assert.Equal(t, int64(42), rerun.id)
	assert.False(t, rerun.claimed, "rerun must hydrate the latest explicit generation")
	w.Stop()
}

// TestWorker_EnqueueAfterStopReturnsErrStopped locks the Stop drain semantics:
// post-Stop sends must not silently fill the buffer (would let new HTTP
// requests succeed but never get processed). Tests Stop+Enqueue without Start
// because Start spawns requeuePending which needs a real *pgxpool.Pool.
func TestWorker_EnqueueAfterStopReturnsErrStopped(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	w.Stop() // safe without Start — cancel guard is nil-safe

	err := w.Enqueue(42)
	assert.ErrorIs(t, err, ports.ErrStopped)
}

// TestWorker_StopDrainsBufferedJobs proves that jobs accepted into the
// channel before/during Stop must not sit forever with no consumer.
func TestWorker_StopDrainsBufferedJobs(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 2, time.Second, logger)
	assert.NoError(t, w.Enqueue(1))
	assert.NoError(t, w.Enqueue(2))
	w.Stop() // no Start — Wait is no-op; drain empties buffer
	assert.Equal(t, 0, len(w.jobs))
	assert.ErrorIs(t, w.Enqueue(3), ports.ErrStopped)
}

func TestWorker_EnqueueDuringStop_ReturnsErrStopped(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWorker(nil, 1, time.Second, logger)
	w.stopped.Store(true)
	assert.ErrorIs(t, w.Enqueue(1), ports.ErrStopped)

	w2 := NewWorker(nil, 1, time.Second, logger)
	assert.NoError(t, w2.Enqueue(9))
	w2.stopped.Store(true)
	// Channel still has capacity; send succeeds then post-check fails.
	err := w2.Enqueue(10)
	assert.ErrorIs(t, err, ports.ErrStopped)
	w2.Stop()
	assert.Equal(t, 0, len(w2.jobs), "Stop must drain leftover jobs")
}

// A panic inside Fetch/screenshot used to kill the API process because the
// worker loop had no recover. The slot also stayed running, so that id could
// never be scheduled again. One poisoned link must not take down /api/*.
func TestPreviewWorker_PanicOnOneJobDoesNotKillTheProcessOrStickTheSlot(t *testing.T) {
	img := "/api/files/images/2.jpg"
	repo := &panicOnIDPreviewRepo{
		panicID: 1,
		items: map[int64]links.PreviewWork{
			2: {
				ID: 2, URL: "https://ok.example/", OGImageURL: &img,
				PreviewStatus: links.StatusPending, UpdatedAt: time.Now(), Generation: 1,
			},
		},
	}
	var logs bytes.Buffer
	w := NewWorker(nil, 1, time.Second, slog.New(slog.NewTextHandler(&logs, nil)))
	w.repo = repo

	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)
	t.Cleanup(func() {
		cancel()
		w.Stop()
	})

	require.NoError(t, w.Enqueue(1))
	require.Eventually(t, func() bool { return repo.saw(1) }, time.Second, 5*time.Millisecond,
		"panicking job never reached SystemGetPreview")

	require.NoError(t, w.Enqueue(2))
	require.Eventually(t, func() bool { return repo.updatedID(2) }, time.Second, 5*time.Millisecond,
		"successor job did not run after the panic")

	w.jobsMu.Lock()
	_, stuck := w.scheduled[1]
	running := w.scheduled[1].running
	w.jobsMu.Unlock()
	assert.False(t, stuck, "panicking job must not leave scheduled[id] behind")
	assert.False(t, running)
	assert.Contains(t, logs.String(), "preview boom")
	assert.Contains(t, logs.String(), "panicked")
}

type panicOnIDPreviewRepo struct {
	mu      sync.Mutex
	panicID int64
	got     []int64
	updated []int64
	items   map[int64]links.PreviewWork
}

func (r *panicOnIDPreviewRepo) SystemGetPreview(_ context.Context, id int64) (links.PreviewWork, error) {
	r.mu.Lock()
	r.got = append(r.got, id)
	r.mu.Unlock()
	if id == r.panicID {
		panic("preview boom")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.items[id], nil
}

func (r *panicOnIDPreviewRepo) SystemUpdatePreviewIfUnchanged(_ context.Context, id int64, _ time.Time, _ int64, _ links.PreviewStatus, _ links.PreviewPatch) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updated = append(r.updated, id)
	return true, nil
}

func (*panicOnIDPreviewRepo) SystemRecordPreviewFetchFailure(context.Context, int64, time.Time, int64, string) (bool, error) {
	return false, nil
}

func (*panicOnIDPreviewRepo) SystemUpdateOGImage(context.Context, int64, string, time.Time, int64) (bool, error) {
	return false, nil
}

func (*panicOnIDPreviewRepo) SystemFinishScreenshotFallback(context.Context, int64, time.Time, int64) (bool, error) {
	return false, nil
}

func (*panicOnIDPreviewRepo) SystemPendingPreviews(context.Context, int) ([]links.PreviewWork, error) {
	return nil, nil
}

func (*panicOnIDPreviewRepo) SystemPendRemotePreviews(context.Context, int) error {
	return nil
}

func (r *panicOnIDPreviewRepo) saw(id int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, got := range r.got {
		if got == id {
			return true
		}
	}
	return false
}

func (r *panicOnIDPreviewRepo) updatedID(id int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, got := range r.updated {
		if got == id {
			return true
		}
	}
	return false
}
