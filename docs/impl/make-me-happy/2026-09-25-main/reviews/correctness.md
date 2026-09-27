# Correctness — `feature/preview-images-rustfs`

Scope: `fb56fff…7e2687f`. The prior REJECT was `GET /api/files/favicons/` answering 400 and a restore that kept the old id with no object. `7e2687f` closes both.

## Previous blockers

- **Read.** `allowedFilePrefixes` and `authorizeKey` include `favicons/` (`screenshot_handler.go`). Ownership is the same `AssertOwned` gate as `images/` and `screenshots/`. `TestProxyFile_ServesOwnedFavicon` returns 200 and the stored bytes. `TestProxyFile_ForeignLinkKeyIs404` covers a foreign favicon. The card, folder tile, and rapid view paint through `storedImageSrc`, which accepts `/api/files/…`. The service worker treats every `/api/files/` path the same.

- **Restore.** `bucketPrefixes`, `objectKeyRE`, `linkObjectID`, and `remapFileKey` include `favicons/`. `realignLinkImageURLs` rewrites `favicon_url` to the new row id and keeps the suffix. Wipe lists those keys via `userObjectKeys` before delete. `TestRestore_RealignsFaviconPrefix` (parent: pass) asserts the new URL, the bytes at `favicons/{newId}{suffix}`, and that the old key is gone. `TestRemapFileKey` and `TestRecordLinkCandidateURLs_FaviconKeyIsOwnedLikeAnImage` lock the unit path. A remote URL that only contains the path is still not an owned key.

## Hunt

No remaining path stores a favicon the card cannot read, and no restore mode leaves the new row on the old id without the object. A missing favicon still does not clear `og_image_url` (`TestProxyFile_MissingFaviconDoesNotClearTheCover`); that matches INV-081 (do not widen the sentinel). `stats.ObjectKeys` still lists only `screenshots/` and `images/`, so `/api/stats/storage` undercounts favicon bytes. It does not serve or restore them.

## Checklist

T-001…T-005 are DONE and in the diff (`89d9db4`, `360209e`, `5031aa1`, `be83cdc`, `7e2687f`). Each has real asserts (`tests_added` 8, 1, 28, 11, 9), not empty checks. The immutability suite is green for this feature (six neighbour tests; not a refactor missing characterization). Slices merged, then `7e2687f` only. `coverage.json` pct is 95.4 (83/87).

VERDICT: APPROVE
