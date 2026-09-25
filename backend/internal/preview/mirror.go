package preview

import (
	"context"
	"fmt"
	"strings"

	"foldex/internal/imageopt"
	"foldex/internal/linkimage"
	"foldex/internal/links"
)

type mirroredAsset struct {
	url *string
	key string
}

func localProxyURL(v *string) bool {
	return v != nil && strings.HasPrefix(*v, "/api/files/")
}

func faviconSettled(v *string) bool {
	return v == nil || *v == "" || localProxyURL(v)
}

// mirrorPreviewImages downloads the resolved og:image and favicon, re-encodes
// them, and returns only /api/files URLs. A nil result clears a remote value.
// manual cover (already /api/files) is left untouched. A favicon is replaced
// when the new object is stored, including a previous local favicon.
func (w *Worker) mirrorPreviewImages(ctx context.Context, link links.PreviewWork, res Result) (favicon, og *string, faviconKey, ogKey string) {
	ogAsset := w.mirrorOne(ctx, link.ID, res.OGImageURL, link.OGImageURL, "images", false)
	favAsset := w.mirrorOne(ctx, link.ID, res.FaviconURL, link.FaviconURL, "favicons", true)
	return favAsset.url, ogAsset.url, favAsset.key, ogAsset.key
}

func (w *Worker) mirrorOne(ctx context.Context, id int64, remote string, existing *string, prefix string, replaceLocal bool) mirroredAsset {
	if !replaceLocal && localProxyURL(existing) {
		return mirroredAsset{}
	}
	if remote == "" || w.uploader == nil {
		return mirroredAsset{}
	}
	body, err := w.fetcher.GetImage(ctx, remote)
	if err != nil {
		w.logger.Info("preview image download failed", "link_id", id, "prefix", prefix, "reason", operationErrorReason(err))
		return mirroredAsset{}
	}
	opt, err := imageopt.OptimizeForStore(body)
	if err != nil {
		w.logger.Warn("preview image rejected", "link_id", id, "prefix", prefix, "err", err)
		return mirroredAsset{}
	}
	storageCtx, cancel := context.WithTimeout(ctx, screenshotStorageTimeout)
	defer cancel()
	stored, err := linkimage.Store(storageCtx, w.uploader, prefix, id, opt.Ext, opt.Data, opt.ContentType)
	if err != nil {
		w.logger.Warn("preview image upload failed", "link_id", id, "prefix", prefix, "err", err)
		return mirroredAsset{}
	}
	return mirroredAsset{url: &stored.URL, key: stored.Key}
}

func (w *Worker) discardUnpublished(ctx context.Context, id int64, keys ...string) {
	for _, key := range keys {
		w.removeStoredObject(ctx, id, key)
	}
}

func (w *Worker) retireReplacedLocals(ctx context.Context, link links.PreviewWork, og, favicon *string, ogKey, faviconKey string) {
	if ogKey != "" && !proxyMatchesKey(og, ogKey) {
		w.removeStoredObject(ctx, link.ID, ogKey)
	}
	if faviconKey != "" && !proxyMatchesKey(favicon, faviconKey) {
		w.removeStoredObject(ctx, link.ID, faviconKey)
	}
	w.removeReplacedLocal(ctx, link.ID, link.OGImageURL, og)
	w.removeReplacedLocal(ctx, link.ID, link.FaviconURL, favicon)
}

func (w *Worker) removeReplacedLocal(ctx context.Context, id int64, previous, published *string) {
	if previous == nil || published == nil || *previous == *published {
		return
	}
	key, ok := linkimage.LocalKey(*previous)
	if !ok || !ownedLinkImageKey(id, key) {
		return
	}
	if current, ok := linkimage.LocalKey(*published); ok && current == key {
		return
	}
	w.removeStoredObject(ctx, id, key)
}

func ownedLinkImageKey(id int64, key string) bool {
	for _, prefix := range []string{"images/", "screenshots/", "favicons/"} {
		if strings.HasPrefix(key, fmt.Sprintf("%s%d.", prefix, id)) {
			return true
		}
	}
	return false
}

func proxyMatchesKey(proxy *string, key string) bool {
	return proxy != nil && *proxy == "/api/files/"+key
}

func (w *Worker) removeStoredObject(ctx context.Context, id int64, key string) {
	if key == "" || w.uploader == nil {
		return
	}
	cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), screenshotStorageTimeout)
	defer cleanupCancel()
	if err := w.uploader.DeleteObject(cleanupCtx, key); err != nil {
		w.logger.Warn("preview image cleanup failed", "link_id", id, "key", key, "err", err)
	}
}
