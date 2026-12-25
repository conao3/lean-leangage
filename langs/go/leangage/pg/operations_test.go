package pg_test

// What an operator relies on: replies that expire, the tables of a database without created_at,
// the timeouts of the pool's connections, readiness, and the roles Lockdown refuses. Each test has
// a database of its own.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/conao3/lean-leangage/langs/go/leangage"
	"github.com/conao3/lean-leangage/langs/go/leangage/pg"
	"github.com/conao3/lean-leangage/langs/go/leangage/pg/pgtest"
)

func (d *db) age(interval string) {
	d.exec("UPDATE leangage_idempotency SET created_at = now() - $1::text::interval", interval)
}

func (d *db) insertExpired(n int64) {
	d.exec("INSERT INTO leangage_idempotency (tenant_id, scope, key, fingerprint, reply, created_at) "+
		"SELECT 9, 'u', i::text, '', '', now() - INTERVAL '2 days' FROM generate_series(1::bigint, $1) i", n)
}

func expire(t *testing.T, e *engine) int64 {
	t.Helper()
	deleted, err := e.ExpireReplies()
	if err != nil {
		t.Fatal(err)
	}
	return deleted
}

func TestExpiredRepliesMakeTheKeyNew(t *testing.T) {
	d := setup(t, "operations_ttl")
	e := d.engine(1, pg.DefaultConfig())
	equal(t, accepted(t, runKeyed(t, e, 1, "k", add{0, 1})), 1, "first")
	d.age("23 hours")
	equal(t, accepted(t, runKeyed(t, e, 1, "k", add{0, 1})), 1, "replayed")
	fails(t, runKeyed(t, e, 1, "k", add{0, 2}), leangage.ErrIdempotencyConflict)
	d.age("25 hours")
	if r := runKeyed(t, e, 1, "k", add{0, -9}); r.err != nil || r.refusal == nil {
		t.Fatalf("a refusal: %+v", r)
	}
	equal(t, d.replies(1), 1, "a refusal leaves the row")
	equal(t, accepted(t, runKeyed(t, e, 1, "k", add{0, 2})), 3, "a new command")
	equal(t, accepted(t, runKeyed(t, e, 1, "k", add{0, 2})), 3, "replayed")
	equal(t, d.replies(1), 1, "replies")
	hasCell(t, d, 1, 0, 3)

	d.age("10 years")
	forever := pg.DefaultConfig()
	forever.IdempotencyTTL = 0
	e = d.engine(1, forever)
	equal(t, accepted(t, runKeyed(t, e, 1, "k", add{0, 2})), 3, "replayed")
	equal(t, expire(t, e), 0, "nothing expires")
	equal(t, d.replies(1), 1, "replies")
}

func TestExpiredRepliesAreDeletedInBatches(t *testing.T) {
	d := setup(t, "operations_expire")
	e := d.engine(1, pg.DefaultConfig())
	d.insertExpired(1001)
	equal(t, expire(t, e), 1000, "a batch")
	equal(t, expire(t, e), 1, "the rest")
	equal(t, expire(t, e), 0, "nothing")
	d.insertExpired(1001)
	equal(t, accepted(t, run(t, e, 1, add{0, 1})), 1, "a request without a key")
	equal(t, d.replies(9), 1001, "deletes nothing")
	equal(t, accepted(t, runKeyed(t, e, 1, "a", add{0, 1})), 2, "a keyed request")
	equal(t, d.replies(9), 1, "a full batch")
	equal(t, accepted(t, runKeyed(t, e, 1, "b", add{0, 1})), 3, "the next one")
	equal(t, d.replies(9), 0, "the next batch at once")
	d.insertExpired(1)
	equal(t, accepted(t, runKeyed(t, e, 1, "c", add{0, 1})), 4, "within a minute")
	equal(t, d.replies(9), 1, "deletes nothing")
	equal(t, d.replies(1), 3, "replies")
}

func TestLockdownAddsTheExpiryToExistingTables(t *testing.T) {
	d := setup(t, "operations_migrate")
	equal(t, accepted(t, runKeyed(t, d.engine(1, pg.DefaultConfig()), 1, "k", add{0, 1})), 1, "first")
	d.exec("ALTER TABLE leangage_idempotency DROP COLUMN created_at")
	if _, err := pg.Connect(cells{}, d.url, 1, pg.DefaultConfig()); !errors.Is(err, leangage.ErrDatabase) {
		t.Fatalf("the engine's role may not alter the table: %v", err)
	}
	if err := pg.Lockdown(cells{}.Tables(), d.adminURL(), pgtest.Owner, pgtest.EngineRole); err != nil {
		t.Fatal(err)
	}
	equal(t, accepted(t, runKeyed(t, d.engine(1, pg.DefaultConfig()), 1, "k", add{0, 1})), 1, "replayed")
	var index bool
	d.query("SELECT to_regclass('leangage_idempotency_created_at') IS NOT NULL", nil, &index)
	equal(t, index, true, "index")
}

func TestTimeoutsFailTheRequest(t *testing.T) {
	d := setup(t, "operations_timeouts")
	blocker := pgtest.Connect(t, d.adminURL())
	for _, statement := range []string{
		"SELECT pg_advisory_lock(1)", "BEGIN", "LOCK TABLE cells IN ACCESS EXCLUSIVE MODE",
	} {
		if _, err := blocker.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	lock, statement := pg.DefaultConfig(), pg.DefaultConfig()
	lock.LockTimeout = 200 * time.Millisecond
	statement.StatementTimeout = 200 * time.Millisecond
	fails(t, run(t, d.engine(1, lock), 1, add{0, 1}), leangage.ErrDatabase)
	fails(t, run(t, d.engine(1, statement), 2, add{0, 1}), leangage.ErrDatabase)
	if _, err := blocker.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*pg.Config){
		"short lock timeout":      func(c *pg.Config) { c.LockTimeout = time.Microsecond },
		"long statement timeout":  func(c *pg.Config) { c.StatementTimeout = 1 << 62 },
		"negative lock timeout":   func(c *pg.Config) { c.LockTimeout = -time.Second },
		"negative TTL":            func(c *pg.Config) { c.IdempotencyTTL = -1 },
		"TTL more than 100 years": func(c *pg.Config) { c.IdempotencyTTL = 1 << 62 },
	} {
		c := pg.DefaultConfig()
		change(&c)
		if _, err := pg.Connect(cells{}, d.url, 1, c); !errors.Is(err, leangage.ErrBroken) {
			t.Errorf("%s: got %v, want ErrBroken", name, err)
		}
	}
}

func TestReadyWhileTheDatabaseAnswers(t *testing.T) {
	d := setup(t, "operations_ready")
	e := d.engine(1, pg.DefaultConfig())
	equal(t, e.Ready(), true, "ready")
	postgres := pgtest.Connect(t, pgtest.Start(t).AdminURL("postgres"))
	if _, err := postgres.Exec(ctx, "DROP DATABASE operations_ready WITH (FORCE)"); err != nil {
		t.Fatal(err)
	}
	equal(t, e.Ready(), false, "ready without the database")
	equal(t, e.Ready(), false, "ready without the database")
}

// Roles belong to the server, which the tests share, so this test makes roles of its own.
func TestLockdownRefusesRolesThatCanDoMore(t *testing.T) {
	d := setup(t, "operations_roles")
	conn := pgtest.Connect(t, d.url)
	refusedCreate := func(when string) {
		t.Helper()
		_, err := conn.Exec(ctx, "CREATE TABLE more (x BIGINT)")
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
			t.Fatalf("CREATE TABLE %s: %v", when, err)
		}
	}
	refusedCreate("after lockdown")
	for _, statement := range []string{
		"DROP ROLE IF EXISTS operations_member, operations_group",
		"CREATE ROLE operations_member LOGIN",
		"CREATE ROLE operations_group NOLOGIN",
		"GRANT operations_group TO operations_member",
		"GRANT CREATE ON SCHEMA public TO PUBLIC, " + pgtest.EngineRole,
	} {
		d.exec(statement)
	}
	lock := func(role string) error {
		return pg.Lockdown(cells{}.Tables(), d.adminURL(), pgtest.Owner, role)
	}
	if err := lock(pgtest.EngineRole); err != nil {
		t.Fatal(err)
	}
	refusedCreate("after PUBLIC and the role had CREATE")
	if err := lock("operations_member"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ give, take, message string }{
		{
			"GRANT " + pgtest.Owner + " TO operations_group",
			"REVOKE " + pgtest.Owner + " FROM operations_group",
			"has the powers of " + pgtest.Owner,
		},
		{
			"GRANT pg_write_server_files TO operations_group",
			"REVOKE pg_write_server_files FROM operations_group",
			"has the powers of pg_write_server_files",
		},
		{
			"ALTER ROLE operations_group CREATEROLE",
			"ALTER ROLE operations_group NOCREATEROLE",
			"has the powers of operations_group",
		},
		{
			"ALTER ROLE operations_group SUPERUSER",
			"ALTER ROLE operations_group NOSUPERUSER",
			"has the powers of operations_group",
		},
		{
			"GRANT CREATE ON SCHEMA public TO operations_group",
			"REVOKE CREATE ON SCHEMA public FROM operations_group",
			"can create in the schema as operations_group",
		},
		{
			"GRANT TRUNCATE ON cells TO operations_group",
			"REVOKE TRUNCATE ON cells FROM operations_group",
			`triggers on "cells" as operations_group`,
		},
	} {
		d.exec(c.give)
		if err := lock("operations_member"); !errors.Is(err, leangage.ErrBroken) || !strings.Contains(err.Error(), c.message) {
			t.Fatalf("%s: got %v, want %q", c.give, err, c.message)
		}
		d.exec(c.take)
	}
	if err := lock("operations_member"); err != nil {
		t.Fatal(err)
	}
}
