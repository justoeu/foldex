package linkimage

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memoryUploader struct {
	objects            map[string][]byte
	deleted            []string
	deleteContextError error
	err                error
}

func (u *memoryUploader) Upload(_ context.Context, key string, data []byte, _ string) error {
	if u.err != nil {
		return u.err
	}
	if u.objects == nil {
		u.objects = make(map[string][]byte)
	}
	u.objects[key] = data
	return nil
}

func (u *memoryUploader) DeleteObject(ctx context.Context, key string) error {
	u.deleted = append(u.deleted, key)
	u.deleteContextError = ctx.Err()
	delete(u.objects, key)
	return nil
}

func TestDeleteTrampolineIsGone(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "storage.go", nil, 0)
	require.NoError(t, err)
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Delete" {
			return true
		}
		t.Fatalf("linkimage.Delete only calls DeleteObject; handlers already hold the uploader")
		return false
	})
}

func TestStoreUsesOperationOwnedKey(t *testing.T) {
	uploader := &memoryUploader{}
	first, err := Store(context.Background(), uploader, "screenshots", 42, "jpg", []byte("one"), "image/jpeg")
	require.NoError(t, err)
	second, err := Store(context.Background(), uploader, "screenshots", 42, "jpg", []byte("two"), "image/jpeg")
	require.NoError(t, err)
	assert.NotEqual(t, first.Key, second.Key)
	assert.Regexp(t, `^screenshots/42\.[0-9a-f-]{36}\.jpg$`, first.Key)
	assert.Equal(t, "/api/files/"+first.Key, first.URL)
}

func TestStoreCleansOperationKeyAfterUploadError(t *testing.T) {
	uploader := &memoryUploader{err: errors.New("partial upload")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Store(ctx, uploader, "screenshots", 42, "jpg", []byte("one"), "image/jpeg")
	require.Error(t, err)
	require.Len(t, uploader.deleted, 1)
	assert.Regexp(t, `^screenshots/42\.[0-9a-f-]{36}\.jpg$`, uploader.deleted[0])
	assert.NoError(t, uploader.deleteContextError)
}

func TestLocalKey(t *testing.T) {
	key, ok := LocalKey("/api/files/screenshots/42.version.jpg")
	assert.True(t, ok)
	assert.Equal(t, "screenshots/42.version.jpg", key)

	key, ok = LocalKey("/api/files/images/42.version.jpg")
	assert.True(t, ok)
	assert.Equal(t, "images/42.version.jpg", key)

	key, ok = LocalKey("/api/files/favicons/42.a1b2c3d4-5555-4666-8777-888899990000.jpg")
	assert.True(t, ok)
	assert.Equal(t, "favicons/42.a1b2c3d4-5555-4666-8777-888899990000.jpg", key)

	for _, value := range []string{
		"https://example.com/api/files/screenshots/42.jpg",
		"https://example.com/api/files/images/42.jpg",
		"https://example.com/api/files/favicons/42.a1b2c3d4-5555-4666-8777-888899990000.jpg",
		"/api/files/notes/x.jpg",
		"/api/files/screenshots/../x",
		"/api/files/images/../x",
		"/api/files/favicons/../x",
		"/api/files//screenshots/42.jpg",
		"/api/files//images/42.jpg",
		"/api/files//favicons/42.a1b2c3d4-5555-4666-8777-888899990000.jpg",
	} {
		_, ok := LocalKey(value)
		assert.False(t, ok, value)
	}
}
