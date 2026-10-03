package importer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"foldex/internal/links"
)

const sampleJSON = `{
  "version": 1,
  "exported_at": "2026-05-11T10:30:00Z",
  "tags": [
    {"name": "jira", "color": "#1f6feb", "icon": "🪲"}
  ],
  "links": [
    {
      "url": "https://jira.example/INV-1",
      "title": "INV-1",
      "tags": ["jira"],
      "click_count": 7,
      "created_at": "2026-05-01T12:00:00Z"
    }
  ]
}`

func TestParseJSON(t *testing.T) {
	f, err := ParseJSON(strings.NewReader(sampleJSON))
	require.NoError(t, err)
	assert.Equal(t, 1, f.Version)
	require.Len(t, f.Tags, 1)
	assert.Equal(t, "jira", f.Tags[0].Name)
	require.NotNil(t, f.Tags[0].Icon)
	assert.Equal(t, "🪲", *f.Tags[0].Icon)
	require.Len(t, f.Links, 1)
	assert.Equal(t, "INV-1", f.Links[0].Title)
	assert.Equal(t, int64(7), f.Links[0].ClickCount)
}

func TestParseJSON_Empty(t *testing.T) {
	f, err := ParseJSON(strings.NewReader(`{"version":1,"tags":[],"links":[]}`))
	require.NoError(t, err)
	assert.Equal(t, 1, f.Version)
	assert.Empty(t, f.Tags)
	assert.Empty(t, f.Links)
}

func TestParseJSON_Malformed(t *testing.T) {
	_, err := ParseJSON(strings.NewReader(`{`))
	require.Error(t, err)
}

func TestParseJSONRejectsTrailingDocument(t *testing.T) {
	for _, trailing := range []string{
		`{"version":1,"tags":[],"links":[]}`,
		`not-json`,
	} {
		_, err := ParseJSON(strings.NewReader(`{"version":1,"tags":[],"links":[]}` + trailing))
		require.Error(t, err)
	}
}

func TestParseJSONAllowsTrailingWhitespace(t *testing.T) {
	f, err := ParseJSON(strings.NewReader("{\"version\":1,\"tags\":[],\"links\":[]} \n\t"))
	require.NoError(t, err)
	assert.Equal(t, 1, f.Version)
}

func TestValidate_HappyPath(t *testing.T) {
	f, err := ParseJSON(strings.NewReader(sampleJSON))
	require.NoError(t, err)
	require.NoError(t, f.Validate())
}

func TestValidate_WrongVersion(t *testing.T) {
	// Version 1 and 2 are both supported (1 = pre-folders, 2 = with folders).
	// Anything else must be rejected.
	f := JSONFile{Version: 99, Tags: []JSONTag{}, Links: []JSONLink{}}
	require.Error(t, f.Validate())
}

func TestValidate_AcceptsBothV1AndV2(t *testing.T) {
	require.NoError(t, JSONFile{Version: 1, Tags: []JSONTag{}, Links: []JSONLink{}}.Validate())
	require.NoError(t, JSONFile{Version: 2, Tags: []JSONTag{}, Folders: []JSONFolder{}, Links: []JSONLink{}}.Validate())
}

func TestValidate_FolderNameEmpty(t *testing.T) {
	f := JSONFile{
		Version: 2,
		Folders: []JSONFolder{{Name: "  ", Color: "#fff"}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_TagNameEmpty(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{{Name: "  ", Color: "#fff"}},
		Links:   []JSONLink{},
	}
	require.Error(t, f.Validate())
}

func TestValidate_TagNameTooLong(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{{Name: strings.Repeat("x", 81), Color: "#fff"}},
		Links:   []JSONLink{},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkURLEmpty(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "", Title: "t"}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkURLRelative(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "/relative/path", Title: "t"}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkURLBadScheme(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "ftp://example.com", Title: "t"}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkDescriptionTooLong(t *testing.T) {
	desc := strings.Repeat("é", links.MaxDescriptionRunes+1)
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", Description: &desc}},
	}
	err := f.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "description too long")
}

func TestValidate_LinkDescriptionAtCapOK(t *testing.T) {
	desc := strings.Repeat("é", links.MaxDescriptionRunes)
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", Description: &desc}},
	}
	require.NoError(t, f.Validate())
}

func TestValidate_LinkTitleTooLong(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: strings.Repeat("x", 501)}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkClickCountAtCapOK(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", ClickCount: maxImportClickCount}},
	}
	require.NoError(t, f.Validate())
}

func TestValidate_LinkClickCountTooLarge(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", ClickCount: maxImportClickCount + 1}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkClickCountNegative(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", ClickCount: -1}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_CumulativeClickCountCap(t *testing.T) {
	links := make([]JSONLink, 100)
	for i := range links {
		links[i] = JSONLink{
			URL:        fmt.Sprintf("https://click-cap.example/%d", i),
			Title:      "click cap",
			ClickCount: 10_000,
		}
	}
	require.NoError(t, JSONFile{Version: 1, Links: links}.Validate())

	links = append(links, JSONLink{
		URL:        "https://click-cap.example/overflow",
		Title:      "overflow",
		ClickCount: 1,
	})
	err := JSONFile{Version: 1, Links: links}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cumulative click_count")
}

func TestValidate_LinkTagNameEmpty(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", Tags: []string{"  "}}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkTagNameTooLong(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", Tags: []string{strings.Repeat("x", 81)}}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkCreatedAtInvalid(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t", CreatedAt: "not-a-date"}},
	}
	require.Error(t, f.Validate())
}

func TestValidate_LinkCreatedAtAbsent(t *testing.T) {
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{},
		Links:   []JSONLink{{URL: "https://example.com", Title: "t"}},
	}
	require.NoError(t, f.Validate())
}

func TestValidate_TagBadColor(t *testing.T) {
	// A url(...) color is exactly the tracking-pixel vector cssvalid exists
	// to block. The importer is a trust boundary (shared/edited JSON), so a
	// bad color must fail validation up front rather than reach the DB.
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{{Name: "evil", Color: `red url("https://evil/exfil")`}},
		Links:   []JSONLink{},
	}
	require.Error(t, f.Validate())
}

func TestValidate_FolderBadColor(t *testing.T) {
	f := JSONFile{
		Version: 2,
		Folders: []JSONFolder{{Name: "evil", Color: `red url("https://evil/exfil")`}},
		Links:   []JSONLink{},
	}
	require.Error(t, f.Validate())
}

func TestValidate_TagGradientColorOK(t *testing.T) {
	// linear-gradient(135deg, #hex, #hex) is the only gradient form the UI
	// produces; it must round-trip through import without being rejected.
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{{Name: "grad", Color: "linear-gradient(135deg, #8B85FF, #6366F1)"}},
		Links:   []JSONLink{},
	}
	require.NoError(t, f.Validate())
}

func TestValidate_EmptyColorOK(t *testing.T) {
	// Empty color means "apply layer will default it"; Validate must not
	// reject it (otherwise legacy v1 exports without colors would all fail).
	f := JSONFile{
		Version: 1,
		Tags:    []JSONTag{{Name: "ok", Color: ""}},
		Folders: []JSONFolder{{Name: "ok", Color: ""}},
		Links:   []JSONLink{},
	}
	require.NoError(t, f.Validate())
}
