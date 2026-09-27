# Spec review — SDD-PREVIEW-IMAGES-RUSTFS

Re-review of `fb56fff…HEAD` (`9fc3f2b`). Spec read from disk after the backup amendment. No product code edited.

## (a) Missing or partial

None.

> "O backup que já existe lista `favicons/` do mesmo jeito que `images/` e `screenshots/`. O ZIP leva o objeto, a restauração remapeia o id e reescreve `favicon_url`."

`bucketPrefixes`, `objectKeyRE`, and `linkObjectID` include `favicons/` next to `images/` and `screenshots/`. Export reads `favicon_url` with the same candidate scan as `og_image_url`, and `listOwnedObjects` walks that prefix, so the ZIP carries the object. `remapFileKey` writes it under the new link id. `realignLinkImageURLs` rewrites `favicon_url` to `/api/files/favicons/{newId}.…`. `TestRestore_RealignsFaviconPrefix` checks that URL, the bytes at the new key, and that wipe removed the old key.

> "O proxy entrega `GET /api/files/favicons/…` com a mesma posse de link que `images/`."

`allowedFilePrefixes` and `authorizeKey` put `favicons/` on the link-id branch (`AssertOwned`, 404).

> "Esta feature não alarga o sentinela."

`healMissingObject` returns unless the key is `screenshots/` or `images/`. A missing favicon does not clear `og_image_url`.

The other in-scope lines still hold: one preview `Fetcher` and a 5 MiB cap, `OptimizeForStore` (ICO unwrapped inside `imageopt`, container not stored, SVG still rejected), `linkimage.Store` prefixes, `LocalKey`, no persisted `http(s)`, bounded remote sweep, short-circuit only when the cover is local and the favicon is local or empty, screenshot only when the cover was not stored, a failed favicon does not keep a remote URL or take a screenshot, the previous local key is deleted only after publish, SPA `src` is `/api/files/` or `blob:`, metadata image fields are blank, and INV-188 plus the ARCHITECTURE preview section record that contract.

Validate still warns only from `og_image_url`. The spec does not ask for that warning. Completeness is the object in the ZIP, which export already does.

## (b) Not asked for

None. Backup and the favicon proxy are the lines quoted above. README, CLAUDE.md, and TASKS.md only restate that contract.

## (c) Wrong versus the spec

None. Favicon realign keeps the `.{uuid}.{ext}` suffix, the persisted shape `/api/files/favicons/{id}.{uuid}.{ext}`.

VERDICT: APPROVE
