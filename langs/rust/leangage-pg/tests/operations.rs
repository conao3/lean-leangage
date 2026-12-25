//! What an operator relies on: replies that expire, the tables of a database without
//! `created_at`, the timeouts of the pool's connections, readiness, and the roles `lockdown`
//! refuses. Each test has a database of its own.

mod common;

use std::time::Duration;

use common::*;
use leangage::{Engine, EngineError, Executed, Idempotency};
use leangage_pg::testing::{ENGINE_ROLE, OWNER, cluster, connect};
use leangage_pg::{Config, PgEngine, lockdown};
use tokio_postgres::error::SqlState;

async fn keyed(engine: &PgEngine<Cells>, k: &str, cmd: Cmd) -> Executed<Cells> {
    let idem = Idempotency {
        scope: "u1".to_owned(),
        key: k.to_owned(),
        fingerprint: format!("{cmd:?}").into_bytes(),
    };
    engine.execute(actor(1), cmd, Some(idem)).await
}

async fn age(db: &Db, interval: &str) {
    db.admin
        .batch_execute(&format!(
            "UPDATE leangage_idempotency SET created_at = now() - INTERVAL '{interval}'"
        ))
        .await
        .unwrap();
}

async fn insert_expired(db: &Db, n: i64) {
    db.admin
        .execute(
            "INSERT INTO leangage_idempotency (tenant_id, scope, key, fingerprint, reply, created_at) \
             SELECT 9, 'u', i::text, '', '', now() - INTERVAL '2 days' FROM generate_series(1::bigint, $1) i",
            &[&n],
        )
        .await
        .unwrap();
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn expired_replies_make_the_key_new() {
    let db = setup("operations_ttl").await;
    let pg = db.engine(1, Config::default()).await;
    assert_eq!(keyed(&pg, "k", add(0, 1)).await, Ok(Ok(1)));
    age(&db, "23 hours").await;
    assert_eq!(keyed(&pg, "k", add(0, 1)).await, Ok(Ok(1)), "replayed");
    assert_eq!(
        keyed(&pg, "k", add(0, 2)).await,
        Err(EngineError::IdempotencyConflict)
    );
    age(&db, "25 hours").await;
    assert_eq!(
        keyed(&pg, "k", add(0, -9)).await,
        Ok(Err(Refused::Negative))
    );
    assert_eq!(db.replies(1).await, 1, "a refusal leaves the row");
    assert_eq!(keyed(&pg, "k", add(0, 2)).await, Ok(Ok(3)), "a new command");
    assert_eq!(keyed(&pg, "k", add(0, 2)).await, Ok(Ok(3)), "replayed");
    assert_eq!(db.replies(1).await, 1);
    assert_eq!(db.cell(1, 0).await, Some(3));

    age(&db, "10 years").await;
    let forever = Config {
        idempotency_ttl: None,
        ..Config::default()
    };
    let pg = db.engine(1, forever).await;
    assert_eq!(keyed(&pg, "k", add(0, 2)).await, Ok(Ok(3)));
    assert_eq!(pg.expire_replies().await, Ok(0));
    assert_eq!(db.replies(1).await, 1);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn expired_replies_are_deleted_in_batches() {
    let db = setup("operations_expire").await;
    let pg = db.engine(1, Config::default()).await;
    insert_expired(&db, 1001).await;
    assert_eq!(pg.expire_replies().await, Ok(1000));
    assert_eq!(pg.expire_replies().await, Ok(1));
    assert_eq!(pg.expire_replies().await, Ok(0));
    insert_expired(&db, 1001).await;
    assert_eq!(pg.execute(actor(1), add(0, 1), None).await, Ok(Ok(1)));
    assert_eq!(db.replies(9).await, 1001, "a request without a key");
    assert_eq!(keyed(&pg, "a", add(0, 1)).await, Ok(Ok(2)));
    assert_eq!(db.replies(9).await, 1, "a full batch");
    assert_eq!(keyed(&pg, "b", add(0, 1)).await, Ok(Ok(3)));
    assert_eq!(db.replies(9).await, 0, "the next batch at once");
    insert_expired(&db, 1).await;
    assert_eq!(keyed(&pg, "c", add(0, 1)).await, Ok(Ok(4)));
    assert_eq!(db.replies(9).await, 1, "within a minute");
    assert_eq!(db.replies(1).await, 3);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn lockdown_adds_the_expiry_to_existing_tables() {
    let db = setup("operations_migrate").await;
    let pg = db.engine(1, Config::default()).await;
    assert_eq!(keyed(&pg, "k", add(0, 1)).await, Ok(Ok(1)));
    db.admin
        .batch_execute("ALTER TABLE leangage_idempotency DROP COLUMN created_at")
        .await
        .unwrap();
    let refused = PgEngine::<Cells>::connect(&db.url, 1, Config::default()).await;
    assert!(
        matches!(refused, Err(EngineError::Database(_))),
        "the engine's role may not alter the table"
    );
    lockdown::<Cells>(&db.admin_url(), OWNER, ENGINE_ROLE)
        .await
        .unwrap();
    let pg = db.engine(1, Config::default()).await;
    assert_eq!(keyed(&pg, "k", add(0, 1)).await, Ok(Ok(1)), "replayed");
    let index: bool = db
        .admin
        .query_one(
            "SELECT to_regclass('leangage_idempotency_created_at') IS NOT NULL",
            &[],
        )
        .await
        .unwrap()
        .get(0);
    assert!(index);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn timeouts_fail_the_request() {
    let db = setup("operations_timeouts").await;
    let limit = Some(Duration::from_millis(200));
    let blocker = connect(&db.admin_url()).await;
    blocker
        .batch_execute(
            "SELECT pg_advisory_lock(1); BEGIN; LOCK TABLE cells IN ACCESS EXCLUSIVE MODE",
        )
        .await
        .unwrap();
    for (tenant, config) in [
        (
            1,
            Config {
                lock_timeout: limit,
                ..Config::default()
            },
        ),
        (
            2,
            Config {
                statement_timeout: limit,
                ..Config::default()
            },
        ),
    ] {
        let pg = db.engine(1, config).await;
        let failed = tokio::time::timeout(
            Duration::from_secs(20),
            pg.execute(actor(tenant), add(0, 1), None),
        )
        .await
        .expect("in time");
        assert!(
            matches!(failed, Err(EngineError::Database(_))),
            "{failed:?}"
        );
        assert_eq!(pg.idle(), 0, "the connection is closed");
    }
    blocker.batch_execute("ROLLBACK").await.unwrap();
    for config in [
        Config {
            lock_timeout: Some(Duration::from_micros(10)),
            ..Config::default()
        },
        Config {
            statement_timeout: Some(Duration::MAX),
            ..Config::default()
        },
        Config {
            idempotency_ttl: Some(Duration::ZERO),
            ..Config::default()
        },
        Config {
            idempotency_ttl: Some(Duration::MAX),
            ..Config::default()
        },
    ] {
        let refused = PgEngine::<Cells>::connect(&db.url, 1, config).await;
        assert!(matches!(refused, Err(EngineError::Broken(_))));
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn ready_while_the_database_answers() {
    let db = setup("operations_ready").await;
    let pg = db.engine(1, Config::default()).await;
    assert!(pg.ready().await);
    assert_eq!(pg.idle(), 1);
    connect(&cluster().admin_url("postgres"))
        .await
        .batch_execute("DROP DATABASE operations_ready WITH (FORCE)")
        .await
        .unwrap();
    assert!(!pg.ready().await);
    assert!(!pg.ready().await);
}

/// Roles belong to the server, which the tests share, so this test makes roles of its own.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn lockdown_refuses_roles_that_can_do_more() {
    let db = setup("operations_roles").await;
    let engine = connect(&db.url).await;
    let created = engine.batch_execute("CREATE TABLE more (x BIGINT)").await;
    assert_eq!(
        created.unwrap_err().code(),
        Some(&SqlState::INSUFFICIENT_PRIVILEGE)
    );
    db.admin
        .batch_execute(&format!(
            "DROP ROLE IF EXISTS operations_member, operations_group; \
             CREATE ROLE operations_member LOGIN; CREATE ROLE operations_group NOLOGIN; \
             GRANT operations_group TO operations_member; \
             GRANT CREATE ON SCHEMA public TO PUBLIC, {ENGINE_ROLE}"
        ))
        .await
        .unwrap();
    let lock = async |role: &str| match lockdown::<Cells>(&db.admin_url(), OWNER, role).await {
        Ok(()) => None,
        Err(EngineError::Broken(message)) => Some(message),
        Err(e) => panic!("{e}"),
    };
    assert_eq!(lock(ENGINE_ROLE).await, None);
    let created = engine.batch_execute("CREATE TABLE more (x BIGINT)").await;
    assert!(created.is_err(), "neither PUBLIC nor the role may create");
    assert_eq!(lock("operations_member").await, None);
    for (give, take, message) in [
        (
            "GRANT leangage_owner TO operations_group".to_owned(),
            "REVOKE leangage_owner FROM operations_group".to_owned(),
            "has the powers of leangage_owner",
        ),
        (
            "GRANT pg_write_server_files TO operations_group".to_owned(),
            "REVOKE pg_write_server_files FROM operations_group".to_owned(),
            "has the powers of pg_write_server_files",
        ),
        (
            "ALTER ROLE operations_group CREATEROLE".to_owned(),
            "ALTER ROLE operations_group NOCREATEROLE".to_owned(),
            "has the powers of operations_group",
        ),
        (
            "ALTER ROLE operations_group SUPERUSER".to_owned(),
            "ALTER ROLE operations_group NOSUPERUSER".to_owned(),
            "has the powers of operations_group",
        ),
        (
            "GRANT CREATE ON SCHEMA public TO operations_group".to_owned(),
            "REVOKE CREATE ON SCHEMA public FROM operations_group".to_owned(),
            "can create in the schema as operations_group",
        ),
        (
            "GRANT TRUNCATE ON cells TO operations_group".to_owned(),
            "REVOKE TRUNCATE ON cells FROM operations_group".to_owned(),
            "triggers on \"cells\" as operations_group",
        ),
    ] {
        db.admin.batch_execute(&give).await.unwrap();
        let refused = lock("operations_member").await.expect(&give);
        assert!(refused.contains(message), "{give}: {refused}");
        db.admin.batch_execute(&take).await.unwrap();
    }
    assert_eq!(lock("operations_member").await, None);
}
