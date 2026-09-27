# Standards — `feature/preview-images-rustfs` (re-review)

Scope: `fb56fff…HEAD`, including `7e2687f`. Sources: CLAUDE.md §4/§7, AGENTS.md, Fowler ch.3. Uncommitted account UI and the service worker are out of scope.

## (a) Documented standards

**No hard breach.**

- **INV-050 / INV-188.** `favicons/` uses the same `authorizeKey` branch as `images/` and `screenshots/`: numeric link id, `AssertOwned`, foreign or absent → 404 `not_found`. `healMissingObject` still runs only for `screenshots/` and `images/`, and only after `ports.IsObjectNotFound`. A missing icon never calls `InvalidateMissingPreview`, so it cannot null `og_image_url`. INV-081’s conditional update stays on the cover URL. The new prefix is `Cache-Control: private`, not the public note-media policy (INV-106).
- **INV-001.** New backup reads use `WHERE user_id = $1`. `realignLinkImageURLs` rewrites only the caller’s new ids. Preview SQL stays in `repository_system.go` under `System*`, which INV-001 already allows for that sweep.
- **INV-077 / no second client.** Unchanged: `GetImage` uses `Fetcher.client`. This commit adds no client, no CRUD service, and no `net/http` import in a repository.
- **§3 / §7.** README (en and pt-BR), ARCHITECTURE, INV-188, and the TASKS log now say the proxy serves `favicons/` and that backup lists, remaps, and realigns them. New comments say why (enumerable BIGSERIAL, heal writes the cover, wipe deletes the old key).

**Non-hard:** `objectKeyRE` and `realignLinkImageURLs` still say the worker stores `<meta og:image>` verbatim. INV-188 forbids that. The `^/api/files/` anchor those comments defend is still right for unswept and restored rows (§7 stale why, not a guarded invariant).

## (b) Fowler (judgement only)

- **Duplicated Code:** `favicons/` is spelled in `LocalKey`, `ownedLinkImageKey`, `allowedFilePrefixes`, `linkObjectID`, `bucketPrefixes`, `objectKeyRE`, and the realign SQL. That split is what let the worker store icons the proxy and backup ignored. One Go slice cannot feed the SQL or the regex. The gates now match.
- **Mysterious Name:** `recordLinkCandidateURLs`’s parameter is still `ogImageURL` while the new caller also passes `favicon_url`.

Not unsafe or unreviewable.

VERDICT: APPROVE
