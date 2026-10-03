//go:build integration

package links_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"foldex/internal/links"
)

func TestDescription_DatabaseCeilingMatchesTheCounter(t *testing.T) {
	ctx, uid, repo, _ := setup(t)
	exact := strings.Repeat("é", links.MaxDescriptionRunes)
	over := exact + "é"

	created, err := repo.Create(ctx, uid, links.CreateInput{
		URL:         "https://desc-cap.example/exact",
		Title:       "exact",
		Description: &exact,
	})
	require.NoError(t, err)
	require.NotNil(t, created.Description)
	assert.Equal(t, exact, *created.Description)

	_, err = repo.Create(ctx, uid, links.CreateInput{
		URL:         "https://desc-cap.example/over",
		Title:       "over",
		Description: &over,
	})
	requireConstraint(t, err, "link_description_len_chk")

	_, err = repo.Update(ctx, uid, created.ID, links.UpdateInput{Description: &over})
	requireConstraint(t, err, "link_description_len_chk")
	kept, err := repo.Get(ctx, uid, created.ID)
	require.NoError(t, err)
	require.NotNil(t, kept.Description)
	assert.Equal(t, exact, *kept.Description, "a rejected update must leave the stored description")

	require.NoError(t, repo.SystemUpdatePreview(ctx, created.ID, links.StatusOK, links.PreviewPatch{Description: &over}))
	fetched, err := repo.Get(ctx, uid, created.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched.Description)
	assert.Equal(t, exact, *fetched.Description, "fetched text is shortened to the ceiling instead of failing the preview write")
}

func requireConstraint(t *testing.T, err error, name string) {
	t.Helper()
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "23514", pgErr.Code)
	assert.Equal(t, name, pgErr.ConstraintName)
}
