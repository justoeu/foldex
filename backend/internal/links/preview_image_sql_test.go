package links

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSystemUpdatePreviewIfUnchanged_ReplacesRemoteImagesOnly(t *testing.T) {
	sql := systemUpdatePreviewIfUnchangedSQL()
	assert.NotContains(t, sql, "COALESCE(NULLIF(og_image_url, ''), $3)")
	assert.NotContains(t, sql, "COALESCE($2, favicon_url)")
	assert.Contains(t, sql, "WHEN og_image_url LIKE '/api/files/%' THEN og_image_url")
	assert.Contains(t, sql, "WHEN $3::text LIKE '/api/files/%' THEN $3")
	assert.Contains(t, sql, "WHEN $2::text LIKE '/api/files/%' THEN $2")
	assert.Contains(t, sql, "WHEN favicon_url LIKE '/api/files/%' THEN favicon_url")
	assert.GreaterOrEqual(t, strings.Count(sql, "ELSE NULL"), 2)
}

func TestSystemPendRemotePreviews_IsBoundedToAbsoluteHTTPURLs(t *testing.T) {
	sql := systemPendRemotePreviewsSQL()
	assert.Contains(t, sql, "LIMIT $1")
	assert.Contains(t, sql, "preview_status <> 'pending'")
	for _, column := range []string{"og_image_url", "favicon_url"} {
		assert.Contains(t, sql, column+" LIKE 'http://%'")
		assert.Contains(t, sql, column+" LIKE 'https://%'")
	}
	assert.NotContains(t, sql, "LIKE '/api/files/%'")
	assert.NotContains(t, sql, "preview_status = 'ok'")
}

func TestSystemRecordPreviewFetchFailure_DoesNotAssignImageColumns(t *testing.T) {
	sql := systemRecordPreviewFetchFailureSQL()
	assert.NotContains(t, sql, "favicon_url")
	assert.NotContains(t, sql, "og_image_url")
	assert.Contains(t, sql, "preview_status = 'failed'")
	assert.Contains(t, sql, "preview_status = 'pending'")
}

func TestSystemPendRemotePreviews_NonPositiveLimitDoesNotQuery(t *testing.T) {
	r := &Repository{}
	require.NoError(t, r.SystemPendRemotePreviews(context.Background(), 0))
	require.NoError(t, r.SystemPendRemotePreviews(context.Background(), -3))
}
