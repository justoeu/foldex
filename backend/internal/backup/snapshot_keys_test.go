package backup

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeepOwnedLinkKeys_ForeignIDDoesNotAppear(t *testing.T) {
	candidates := map[string][]int64{
		"screenshots/99.jpg": {99},
	}
	owned := map[int64]struct{}{12: {}}
	seen := map[string]struct{}{}
	require.NoError(t, keepOwnedLinkKeys(candidates, owned, func(key string) error {
		seen[key] = struct{}{}
		return nil
	}))
	assert.Empty(t, seen)
}

func TestKeepOwnedLinkKeys_TwoHitsKeepOwnedID(t *testing.T) {
	candidates := map[string][]int64{}
	require.NoError(t, recordLinkCandidateURLs(`/api/files/screenshots/12.jpg`, candidates))
	require.NoError(t, recordLinkCandidateURLs(`https://evil.example/x /api/files/screenshots/12.jpg`, candidates))
	owned := map[int64]struct{}{12: {}}
	seen := map[string]struct{}{}
	require.NoError(t, keepOwnedLinkKeys(candidates, owned, func(key string) error {
		seen[key] = struct{}{}
		return nil
	}))
	assert.Equal(t, map[string]struct{}{"screenshots/12.jpg": {}}, seen)
}

func TestRecordLinkCandidateURLs_FaviconKeyIsOwnedLikeAnImage(t *testing.T) {
	const key = "favicons/12.a1b2c3d4-5555-4666-8777-888899990000.jpg"
	candidates := map[string][]int64{}
	require.NoError(t, recordLinkCandidateURLs("/api/files/"+key, candidates))
	require.NoError(t, recordLinkCandidateURLs("https://evil.example/api/files/"+key, candidates))
	owned := map[int64]struct{}{12: {}}
	seen := map[string]struct{}{}
	require.NoError(t, keepOwnedLinkKeys(candidates, owned, func(got string) error {
		seen[got] = struct{}{}
		return nil
	}))
	assert.Equal(t, map[string]struct{}{key: {}}, seen)
}

func TestRecordLinkCandidateURLs_RefusesPastTheCandidateCeiling(t *testing.T) {
	candidates := make(map[string][]int64, maxBackupFileEntries)
	for i := 1; i <= maxBackupFileEntries; i++ {
		candidates[fmt.Sprintf("images/%d.jpg", i)] = []int64{int64(i)}
	}
	err := recordLinkCandidateURLs(
		"/api/files/favicons/999999.a1b2c3d4-5555-4666-8777-888899990000.jpg",
		candidates,
	)
	require.Error(t, err)
}
