-- 000051_link_description_length
--
-- link.description was unbounded TEXT. The dialog, the save validation and
-- the JSON import all stop at 5000 characters; a writer that skips them
-- could still store more. length() counts characters, the same unit as that
-- counter, so a two-byte letter still counts as one.
--
-- Rows are not rewritten. The CHECK fails if any description is already
-- longer than 5000, which is the signal to look before migrating.

ALTER TABLE link
    ADD CONSTRAINT link_description_len_chk
    CHECK (description IS NULL OR length(description) <= 5000);
