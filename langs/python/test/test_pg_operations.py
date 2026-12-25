"""What an operator relies on: replies that expire, the tables of a database without `created_at`, the
timeouts of the pool's connections, readiness, and the roles `lockdown` refuses. Each test has a
database of its own."""

import time

import psycopg
import pytest
from leangage import Broken, DatabaseError, IdempotencyConflict, Refused
from leangage.pg import Config, PgEngine, lockdown
from leangage.pg.testing import ENGINE_ROLE, OWNER, cluster, connect
from pg_common import CELLS, Add, Db, actor, setup


def keyed(pg: PgEngine, key: str, cmd: Add) -> int:
    return pg.execute_idempotent(actor(1), "u1", key, repr(cmd).encode(), cmd)


def age(db: Db, interval: str) -> None:
    db.admin.execute(
        "UPDATE leangage_idempotency SET created_at = now() - $1::text::interval",
        [interval],
    )


def insert_expired(db: Db, n: int) -> None:
    db.admin.execute(
        "INSERT INTO leangage_idempotency (tenant_id, scope, key, fingerprint, reply, created_at) "
        "SELECT 9, 'u', i::text, '', '', now() - INTERVAL '2 days' "
        "FROM generate_series(1::bigint, $1::bigint) i",
        [n],
    )


def test_expired_replies_make_the_key_new() -> None:
    db = setup("operations_ttl")
    pg = db.engine(1)
    assert keyed(pg, "k", Add(0, 1)) == 1
    age(db, "23 hours")
    assert keyed(pg, "k", Add(0, 1)) == 1, "replayed"
    with pytest.raises(IdempotencyConflict):
        keyed(pg, "k", Add(0, 2))
    age(db, "25 hours")
    with pytest.raises(Refused):
        keyed(pg, "k", Add(0, -9))
    assert db.replies(1) == 1, "a refusal leaves the row"
    assert keyed(pg, "k", Add(0, 2)) == 3, "a new command"
    assert keyed(pg, "k", Add(0, 2)) == 3, "replayed"
    assert db.replies(1) == 1
    assert db.cell(1, 0) == 3

    age(db, "10 years")
    pg = db.engine(1, Config(idempotency_ttl=None))
    assert keyed(pg, "k", Add(0, 2)) == 3
    assert pg.expire_replies() == 0
    assert db.replies(1) == 1


def test_expired_replies_are_deleted_in_batches() -> None:
    db = setup("operations_expire")
    pg = db.engine(1)
    insert_expired(db, 1001)
    assert [pg.expire_replies() for _ in range(3)] == [1000, 1, 0]
    insert_expired(db, 1001)
    assert pg.execute(actor(1), Add(0, 1)) == 1
    assert db.replies(9) == 1001, "a request without a key"
    assert keyed(pg, "a", Add(0, 1)) == 2
    assert db.replies(9) == 1, "a full batch"
    assert keyed(pg, "b", Add(0, 1)) == 3
    assert db.replies(9) == 0, "the next batch at once"
    insert_expired(db, 1)
    assert keyed(pg, "c", Add(0, 1)) == 4
    assert db.replies(9) == 1, "within a minute"
    assert db.replies(1) == 3


def test_lockdown_adds_the_expiry_to_existing_tables() -> None:
    db = setup("operations_migrate")
    assert keyed(db.engine(1), "k", Add(0, 1)) == 1
    db.admin.execute("ALTER TABLE leangage_idempotency DROP COLUMN created_at")
    with pytest.raises(DatabaseError):  # the engine's role may not alter the table
        db.engine(1)
    lockdown(CELLS, db.admin_url(), OWNER, ENGINE_ROLE)
    assert keyed(db.engine(1), "k", Add(0, 1)) == 1, "replayed"
    assert db.one("SELECT to_regclass('leangage_idempotency_created_at') IS NOT NULL")


def test_timeouts_fail_the_request() -> None:
    db = setup("operations_timeouts")
    with connect(db.admin_url()) as blocker:
        blocker.execute("SELECT pg_advisory_lock(1)")
        blocker.execute("BEGIN")
        blocker.execute("LOCK TABLE cells IN ACCESS EXCLUSIVE MODE")
        for tenant, config in [
            (1, Config(lock_timeout=0.2)),
            (2, Config(statement_timeout=0.2)),
        ]:
            pg = db.engine(1, config)
            started = time.monotonic()
            with pytest.raises(DatabaseError):
                pg.execute(actor(tenant), Add(0, 1))
            assert time.monotonic() - started < 20
        blocker.execute("ROLLBACK")


@pytest.mark.parametrize(
    "config",
    [
        Config(lock_timeout=0.0001),
        Config(lock_timeout=float("nan")),
        Config(statement_timeout=3e6),
        Config(idempotency_ttl=0),
        Config(idempotency_ttl=float("inf")),
    ],
)
def test_bounds_of_the_configuration(config: Config) -> None:
    with pytest.raises(ValueError):
        PgEngine.connect(CELLS, "host=/nowhere", 1, config)


def test_ready_while_the_database_answers() -> None:
    db = setup("operations_ready")
    pg = db.engine(1)
    assert pg.ready()
    with connect(cluster().admin_url("postgres")) as postgres:
        postgres.execute("DROP DATABASE operations_ready WITH (FORCE)")
    assert not pg.ready()
    assert not pg.ready()


def test_ready_waits_two_seconds_for_a_connection() -> None:
    db = setup("operations_busy")
    pg = db.engine(1)
    conn = pg._pool.get()
    started = time.monotonic()
    assert not pg.ready()
    assert not pg.ready()
    assert 3.5 < time.monotonic() - started < 15
    pg._pool.put(conn, True)
    assert pg.ready()


# Roles belong to the server, which the tests share, so this test makes roles of its own.
def test_lockdown_refuses_roles_that_can_do_more() -> None:
    db = setup("operations_roles")
    with (
        connect(db.url) as engine,
        pytest.raises(psycopg.errors.InsufficientPrivilege),
    ):
        engine.execute("CREATE TABLE more (x BIGINT)")
    for statement in [
        "DROP ROLE IF EXISTS operations_member, operations_group",
        "CREATE ROLE operations_member LOGIN",
        "CREATE ROLE operations_group NOLOGIN",
        "GRANT operations_group TO operations_member",
        f"GRANT CREATE ON SCHEMA public TO PUBLIC, {ENGINE_ROLE}",
    ]:
        db.admin.execute(statement)
    lockdown(CELLS, db.admin_url(), OWNER, ENGINE_ROLE)
    with (
        connect(db.url) as engine,
        pytest.raises(psycopg.errors.InsufficientPrivilege),
    ):
        engine.execute("CREATE TABLE more (x BIGINT)")
    lockdown(CELLS, db.admin_url(), OWNER, "operations_member")
    for give, take, message in [
        (
            f"GRANT {OWNER} TO operations_group",
            f"REVOKE {OWNER} FROM operations_group",
            f"has the powers of {OWNER}",
        ),
        (
            "GRANT pg_write_server_files TO operations_group",
            "REVOKE pg_write_server_files FROM operations_group",
            "has the powers of pg_write_server_files",
        ),
        (
            "ALTER ROLE operations_group CREATEROLE",
            "ALTER ROLE operations_group NOCREATEROLE",
            "has the powers of operations_group",
        ),
        (
            "ALTER ROLE operations_group SUPERUSER",
            "ALTER ROLE operations_group NOSUPERUSER",
            "has the powers of operations_group",
        ),
        (
            "GRANT CREATE ON SCHEMA public TO operations_group",
            "REVOKE CREATE ON SCHEMA public FROM operations_group",
            "can create in the schema as operations_group",
        ),
        (
            "GRANT TRUNCATE ON cells TO operations_group",
            "REVOKE TRUNCATE ON cells FROM operations_group",
            'triggers on "cells" as operations_group',
        ),
    ]:
        db.admin.execute(give)
        with pytest.raises(Broken, match=message):
            lockdown(CELLS, db.admin_url(), OWNER, "operations_member")
        db.admin.execute(take)
    lockdown(CELLS, db.admin_url(), OWNER, "operations_member")
