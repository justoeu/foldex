package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RequiredSchemaVersion is the newest migration this binary's queries depend on.
//
// Bump it whenever a migration adds something the Go code READS or WRITES —
// not merely when a migration lands. It is the number that turns "your database
// is older than your binary" into a boot failure instead of a 500 hours later.
//
// Migration 000038 deliberately does NOT bump it: it adds an INDEX, and no
// query depends on an index existing — the same SQL returns the same rows
// without it, only slower. Bumping here would refuse the boot of every
// instance that has not run the migration yet, trading a real outage for a
// planner improvement.
//
// 41 was ADR-43 PR5: the BACKEND started reading backup_run (000040) and
// expecting role_permission's instance.backup seed (000041) — before PR5 only
// the agent touched that table, which is why 000040 itself did not bump this.
// 42 is ADR-44: the backend reads and writes backup_schedule and reads
// backup_agent_state (the agenda surface). 43 unifies the four per-job
// scheduling vocabularies stored in backup_schedule.config into one document
// — the backend writes the new shape, and an unmigrated database would still
// hold rows in the old one. Distinct from backupagent.RequiredSchemaVersion —
// also 43 now, but tracked separately because the two binaries' dependencies
// move independently. 45 is ADR-46: 000044 adds the audit trail's context
// columns (ip, ip_trusted, user_agent) and its content columns (entity_kind,
// entity_id, subject), which every audit write now populates and both read
// projections select; 000045 adds ip_block, which the enforcement middleware
// reads on the request path. An unmigrated database would fail the first
// INSERT into audit_log — that is, on the first login — so this is a hard
// floor rather than a degradation.
//
// ADR-47 adds no migration at all, and that is a measured result rather than an
// oversight. It was drafted with a 000046 creating audit_log_ip_time_idx on
// (ip, created_at DESC); EXPLAIN ANALYZE over a 1.2M-row trail showed all six
// of the anomaly and observation queries choosing audit_log_action_created_idx
// instead, because every one of them carries an EQUALITY on action next to the
// range on created_at — exactly what 000033's index is shaped for and what
// 000044's comment predicted. The unused index measured +43% on bulk INSERT and
// 18 MB on a 102 MB table, so it was pure cost. It was removed before shipping.
//
// The rest of ADR-47 does not move the floor either: the abuse policy lives in
// app_setting, a table that has existed since 000016, and audit_log.action has
// no enumeration to extend (000033 constrains only its LENGTH), so a database
// at 45 accepts auth.rate_limited exactly as it accepts every other action.
//
// 46 is entity_click_stats (000046): ranking sorts JOIN that projection, and
// clicklog.Record UPSERTs it. An unmigrated database 500s the first /go click
// and every click/recent list.
// 50 is 000050: it revokes the admin grant 000049 seeded for
// instance.backup_download. The floor moves because a database still carrying
// that row and a binary that treats the permission as locked disagree about
// who may hold a dump — and the honest reading of that disagreement is "this
// database predates the fix".
//
// 49 is backup_download (000049): the artifact download handler INSERTs a
// reservation before every stream and counts the rows back to enforce the
// per-administrator ceiling (ADR-48 / INV-187). An unmigrated database fails
// the reservation, which fails the download closed — the safe direction, but a
// 500 the operator cannot act on, so the floor moves.
//
// 47 and 48 (note_public_opt_in, link_public_opt_in) do not appear here on
// purpose: nothing in the backend reads or writes those columns yet.
//
// 51 (link description length) does not move the floor. It adds a CHECK, and
// no query reads or writes a new column. The dialog and the DTO already
// reject a longer description, so an unmigrated database still serves those
// writes. The preview worker shortens fetched text to the same ceiling, so a
// third-party description cannot fail the UPDATE.
const RequiredSchemaVersion = 50

// ErrSchemaOutdated is returned when the database has not been migrated.
var ErrSchemaOutdated = errors.New("db: schema is older than this binary requires")

// CheckSchemaVersion refuses to let the process continue against a database
// that has not been migrated.
//
// Migrations in this project are applied deliberately (`make migrate-up`), not
// on boot — a schema change on a container restart is not something an operator
// should discover after the fact. The cost of that choice is this check.
//
// Without it the failure is both delayed and irreversible: with AUTH_ENABLED on,
// an operator who upgrades the image without migrating still completes the setup
// screen successfully, because bootstrap issues a session directly and never
// touches the new columns. That consumes the ONE-SHOT setup step. The break
// arrives on their next sign-in, as a generic 500 from a query naming a column
// that does not exist — with no way back to the setup screen and nothing on
// screen saying "run the migrations".
func CheckSchemaVersion(ctx context.Context, pool *pgxpool.Pool) error {
	var version int64
	var dirty bool
	err := pool.QueryRow(ctx,
		`SELECT version, dirty FROM schema_migrations LIMIT 1`).Scan(&version, &dirty)

	if errors.Is(err, pgx.ErrNoRows) || isUndefinedTable(err) {
		return fmt.Errorf("%w: no migrations have been applied at all — run `make migrate-up` "+
			"(or `migrate -path db/migrations -database \"$DB_URL\" up`) before starting the backend",
			ErrSchemaOutdated)
	}
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if dirty {
		return fmt.Errorf("%w: migration %d is marked DIRTY, which means it failed part way. "+
			"Inspect it, fix the database, then `migrate ... force %d` before starting",
			ErrSchemaOutdated, version, version)
	}
	if version < RequiredSchemaVersion {
		return fmt.Errorf("%w: database is at migration %d, this build needs %d — "+
			"run `make migrate-up` before starting the backend",
			ErrSchemaOutdated, version, RequiredSchemaVersion)
	}
	return nil
}

// isUndefinedTable reports whether err is Postgres 42P01.
//
// A database that has never been migrated has no schema_migrations table at
// all, which is the commonest shape of this failure — a fresh volume, or a
// DB_URL pointing at the wrong database.
func isUndefinedTable(err error) bool {
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "42P01"
}
