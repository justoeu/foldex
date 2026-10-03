package links

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"foldex/internal/pkg/domainerr"
	"foldex/internal/pkg/jsonopt"
	"foldex/internal/pkg/listquery"
	"foldex/internal/pkg/slug"
	"foldex/internal/tags"
)

// Maximum byte lengths enforced by the Create/Update DTOs. Exported so the
// URL-metadata pre-fetch handler (and any future surface that produces text
// destined for these fields) can truncate to the same limits the Save path
// will accept — pre-fill that returns a title longer than the DTO accepts
// would be a self-inflicted UX bug (user clicks Save → 400 invalid_input).
const (
	MaxTitleBytes = 500
	// MaxDescriptionRunes is what the link dialog counts. A byte cap would
	// stop "descrição" short of the number on the counter: those characters
	// are one rune and two bytes.
	MaxDescriptionRunes = 5000
)

type CreateInput struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	// Slug is optional on create — when nil/empty the repository derives it
	// from Title via slug.Slugify (with auto-suffix on collision).
	Slug        *string            `json:"slug"`
	Description *string            `json:"description"`
	TagIDs      []int64            `json:"tag_ids"`
	PendingTags []tags.CreateInput `json:"pending_tags"`
	Pinned      bool               `json:"pinned"`
	// IsPublic opts the link into the anonymous /go/{slug} redirect. Default
	// false: a title-derived slug is guessable, so the destination cannot
	// rest on it (SEC-SEN-002). The owner's own session always resolves.
	IsPublic bool `json:"is_public"`
	// CheckInterval opts the link into the changecheck worker. Nil/empty =
	// disabled. Must be one of "hourly"/"daily"/"weekly" or Validate rejects.
	CheckInterval *string `json:"check_interval"`
	FolderID      *int64  `json:"folder_id"`
}

func (c *CreateInput) Normalize() {
	c.URL = strings.TrimSpace(c.URL)
	c.Title = strings.TrimSpace(c.Title)
	if c.Title == "" {
		c.Title = c.URL
	}
	if c.Slug != nil {
		s := strings.TrimSpace(*c.Slug)
		if s == "" {
			c.Slug = nil
		} else {
			c.Slug = &s
		}
	}
	if c.CheckInterval != nil {
		s := strings.TrimSpace(*c.CheckInterval)
		if s == "" {
			c.CheckInterval = nil
		} else {
			c.CheckInterval = &s
		}
	}
	tags.NormalizeCreateInputs(c.PendingTags)
}

func (c CreateInput) Validate() error {
	if c.URL == "" {
		return errMsg("url is required")
	}
	if err := ValidateAbsoluteHTTPURL(c.URL); err != nil {
		return errMsg(err.Error())
	}
	if len(c.Title) > MaxTitleBytes {
		return errMsg("title too long (max 500)")
	}
	if c.Description != nil && utf8.RuneCountInString(*c.Description) > MaxDescriptionRunes {
		return errMsg("description too long (max 5000)")
	}
	if c.Slug != nil && !slug.IsValid(*c.Slug) {
		return errMsg(slug.InvalidFormatMessage)
	}
	if c.CheckInterval != nil && !ValidCheckInterval(*c.CheckInterval) {
		return errMsg("check_interval must be one of hourly, daily, weekly")
	}
	if err := tags.ValidateCreateInputs(c.PendingTags); err != nil {
		return errMsg(err.Error())
	}
	return nil
}

type UpdateInput struct {
	URL         *string            `json:"url"`
	Title       *string            `json:"title"`
	Description *string            `json:"description"`
	TagIDs      *[]int64           `json:"tag_ids"`
	PendingTags []tags.CreateInput `json:"pending_tags"`
	Pinned      *bool              `json:"pinned"`
	// IsPublic: absent → keep the current visibility, true/false → set it.
	// Explicit null also means don't touch, matching the tri-state contract
	// of every other optional field here.
	IsPublic *bool `json:"is_public"`
	// FolderID has 3 states by intent:
	//   field absent in JSON → don't touch
	//   {"folder_id": N}     → assign to folder N
	//   {"folder_id": null}  → clear (no folder)
	// We can't disambiguate "absent" vs "null" with a `*int64` alone, so we
	// carry an explicit FolderIDSet flag that the JSON decoder flips in
	// UnmarshalJSON (see helper below).
	FolderID    *int64 `json:"-"`
	FolderIDSet bool   `json:"-"`
	// Slug shares the same tri-state pattern: absent → don't touch,
	// {"slug": "foo-bar"} → set explicitly, {"slug": null} → regenerate
	// from title via slug.Slugify().
	Slug    *string `json:"-"`
	SlugSet bool    `json:"-"`
	// CheckInterval tri-state: absent → don't touch, {"check_interval": "daily"}
	// → set, {"check_interval": null} → opt out (clears all change-check state
	// in the repository).
	CheckInterval    *string `json:"-"`
	CheckIntervalSet bool    `json:"-"`
	// IfMatchUpdatedAt is optional optimistic concurrency (RACE-HER-012):
	// when set, UPDATE requires row.updated_at equality; 0 rows → 409 conflict.
	// Omitted = last-writer-wins (default single-user clients).
	IfMatchUpdatedAt *time.Time `json:"if_match_updated_at"`
}

func (u *UpdateInput) Normalize() {
	if u.URL != nil {
		s := strings.TrimSpace(*u.URL)
		u.URL = &s
	}
	if u.Title != nil {
		s := strings.TrimSpace(*u.Title)
		u.Title = &s
	}
	tags.NormalizeCreateInputs(u.PendingTags)
}

func (u UpdateInput) Validate() error {
	if u.URL != nil {
		if *u.URL == "" {
			return errMsg("url is required")
		}
		if err := ValidateAbsoluteHTTPURL(*u.URL); err != nil {
			return errMsg(err.Error())
		}
	}
	if u.Title != nil {
		if *u.Title == "" {
			return errMsg("title is required")
		}
		if len(*u.Title) > MaxTitleBytes {
			return errMsg("title too long (max 500)")
		}
	}
	if u.Description != nil && utf8.RuneCountInString(*u.Description) > MaxDescriptionRunes {
		return errMsg("description too long (max 5000)")
	}
	// Slug: explicit value must pass the same check the DB enforces. A
	// `null` payload (SlugSet=true, Slug=nil) means "regenerate from
	// title" — that's handled by the repository, not validated here.
	if u.SlugSet && u.Slug != nil && !slug.IsValid(*u.Slug) {
		return errMsg(slug.InvalidFormatMessage)
	}
	if u.CheckIntervalSet && u.CheckInterval != nil && !ValidCheckInterval(*u.CheckInterval) {
		return errMsg("check_interval must be one of hourly, daily, weekly")
	}
	if err := tags.ValidateCreateInputs(u.PendingTags); err != nil {
		return errMsg(err.Error())
	}
	return nil
}

type ListQuery = listquery.Params

// UnmarshalJSON for UpdateInput preserves the "null vs absent" distinction
// on `folder_id` and `slug` (both tri-state). For each: presence flips the
// *Set flag true; explicit `null` keeps the value pointer nil with the flag
// true (= clear/regenerate); absence leaves both untouched.
func (u *UpdateInput) UnmarshalJSON(data []byte) error {
	type alias UpdateInput
	aux := struct {
		FolderID      json.RawMessage `json:"folder_id"`
		Slug          json.RawMessage `json:"slug"`
		CheckInterval json.RawMessage `json:"check_interval"`
		*alias
	}{alias: (*alias)(u)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	var err error
	if u.FolderIDSet, u.FolderID, err = jsonopt.DecodeOptionalInt64(aux.FolderID); err != nil {
		return err
	}
	if u.SlugSet, u.Slug, err = jsonopt.DecodeOptionalString(aux.Slug); err != nil {
		return err
	}
	if u.CheckIntervalSet, u.CheckInterval, err = jsonopt.DecodeOptionalString(aux.CheckInterval); err != nil {
		return err
	}
	return nil
}

func errMsg(s string) error { return domainerr.InvalidInput(s) }
