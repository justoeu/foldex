package preview

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"foldex/internal/links"

	"github.com/stretchr/testify/assert"
)

type errUploader struct {
	fakeUploader
	deleteErr error
}

func (e *errUploader) DeleteObject(ctx context.Context, key string) error {
	e.deleted = append(e.deleted, key)
	e.deleteContextErrors = append(e.deleteContextErrors, ctx.Err())
	return e.deleteErr
}

func TestMirrorOne_SkipsEmptyRemoteAndMissingUploader(t *testing.T) {
	w := &Worker{logger: slog.New(slog.DiscardHandler)}
	got := w.mirrorOne(context.Background(), 7, "", nil, "images", false)
	assert.Nil(t, got.url)
	assert.Empty(t, got.key)

	got = w.mirrorOne(context.Background(), 7, "https://cdn.example/a.png", nil, "images", true)
	assert.Nil(t, got.url)
	assert.Empty(t, got.key)
}

func TestMirrorOne_UploadErrorReturnsNothing(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	png := workerTestPNG(t)
	srv := previewImagePage(t, png)
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.DiscardHandler))
	trustPreviewTestServer(t, w, srv)
	w.uploader = &fakeUploader{err: errors.New("disk full")}

	got := w.mirrorOne(context.Background(), 7, srv.URL+"/cover.png", nil, "images", true)
	assert.Nil(t, got.url)
	assert.Empty(t, got.key)
}

func TestRetireReplacedLocals_DeletesOrphanAndPreviousFavicon(t *testing.T) {
	up := &errUploader{deleteErr: errors.New("gone")}
	w := &Worker{uploader: up, logger: slog.New(slog.DiscardHandler)}
	prev := "/api/files/favicons/9.old.jpg"
	next := "/api/files/favicons/9.next.jpg"
	link := links.PreviewWork{ID: 9, FaviconURL: &prev}
	w.retireReplacedLocals(context.Background(), link, nil, &next, "images/9.orphan.jpg", "favicons/9.dropped.jpg")
	w.removeReplacedLocal(context.Background(), 9, &next, &next)

	assert.Contains(t, up.deleted, "images/9.orphan.jpg")
	assert.Contains(t, up.deleted, "favicons/9.dropped.jpg")
	assert.Contains(t, up.deleted, "favicons/9.old.jpg")
	assert.NotContains(t, up.deleted, "favicons/9.next.jpg")
}

func TestRemoveStoredObject_SkipsEmptyKey(t *testing.T) {
	up := &fakeUploader{}
	w := &Worker{uploader: up, logger: slog.New(slog.DiscardHandler)}
	w.removeStoredObject(context.Background(), 1, "")
	assert.Empty(t, up.deleted)
}

func TestMirrorOne_DownloadErrorReturnsNothing(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	w := NewWorker(nil, 1, 2*time.Second, slog.New(slog.DiscardHandler))
	w.uploader = &fakeUploader{}

	got := w.mirrorOne(context.Background(), 7, srv.URL, nil, "images", true)
	assert.Nil(t, got.url)
	assert.Empty(t, got.key)
	assert.Empty(t, w.uploader.(*fakeUploader).uploads)
}

func TestRemoveReplacedLocal_KeepsTheKeyThatWasJustPublished(t *testing.T) {
	up := &fakeUploader{}
	w := &Worker{uploader: up, logger: slog.New(slog.DiscardHandler)}
	same := "/api/files/favicons/9.same.jpg"
	w.removeReplacedLocal(context.Background(), 9, &same, &same)
	assert.Empty(t, up.deleted)
}

func TestOwnedLinkImageKey_RejectsAForeignObject(t *testing.T) {
	assert.False(t, ownedLinkImageKey(3, "notes/3.abc.jpg"))
	assert.False(t, ownedLinkImageKey(3, "images/4.abc.jpg"))
	assert.True(t, ownedLinkImageKey(3, "images/3.abc.jpg"))
}
