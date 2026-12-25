//! An engine that stores each tenant's snapshot in PostgreSQL, as `Leangage.Storage.Stored`
//! describes. It is trusted: no theorem covers this file.
//!
//! At start it creates the kernel's tables that do not exist with the statements of the generated
//! `create` and `render`. Each command runs in one `SERIALIZABLE` transaction: it reads the tenant's version,
//! takes the snapshot it remembers for that version or else reads the tenant's rows with the
//! generated `select` of every table. A service combines `load` and `transition` in
//! `load_transition` on a cache miss. The engine sends the statements `compile` makes of the `plan`
//! of each write. The only other statements are the constant ones of this file: the transaction
//! control, the advisory locks, and the framework's tables `leangage_idempotency` and
//! `leangage_version`.
//!
//! The contract (the engine's side of `Storage.Stored`):
//!
//! 1. One attempt reads one tenant, calls `transition`, writes and commits in one `SERIALIZABLE`
//!    transaction.
//! 2. A retry opens a new transaction, reads the tenant again (item 8) and calls `transition`
//!    again. An attempt is retried after a lost connection, SQLSTATE 40001, 40P01, 57P01, 57P02 or
//!    53200 from a full table of serializable conflicts, and, with an idempotency key, 23505 and a
//!    lost COMMIT; at most [`Config::max_attempts`] attempts, 20 by default.
//! 3. A refused command rolls back and writes no row.
//! 4. The app's writes and the reply stored under an idempotency key commit in one transaction.
//! 5. The tenant's advisory lock is taken before `BEGIN` and released before the connection
//!    returns to the pool; a connection that fails to release it is closed.
//! 6. A command `read_only` accepts runs in a `SERIALIZABLE READ ONLY DEFERRABLE` transaction,
//!    without the advisory lock and without an idempotency key (a keyed request takes the write
//!    path), and fails if its write set stores a row.
//! 7. A request without an idempotency key whose connection is lost during COMMIT, or whose
//!    COMMIT fails with 57P01 or 57P02, fails with [`EngineError::CommitUnknown`].
//! 8. A transaction whose write set stores a row advances the tenant's row of `leangage_version`
//!    by one (from 0 when it has none). An attempt reads that row first and runs the command on the
//!    snapshot the engine remembers for the tenant at that version, or, when it remembers none, on
//!    the snapshot `load` builds of the rows it reads. After a commit the engine remembers the
//!    snapshot `apply` computed, at the version the transaction left; after a refusal, and on the
//!    read-only path, the snapshot the command ran on; after any other end of the attempt, a COMMIT
//!    of unknown outcome included, it drops the snapshot the attempt held. It remembers at most
//!    [`Config::cache_tenants`] tenants and forgets the one it used least recently.
//! 9. A stored reply answers a repeat for [`Config::idempotency_ttl`], by the database's clock.
//!    Afterwards the key is new: the transaction of an accepted command replaces the row. Before a
//!    keyed request, at most once a minute, the engine deletes up to 1000 expired rows of any
//!    tenant in a transaction of its own, whose failure no request sees.
//!
//! Every request runs in a task of its own, so a caller that stops waiting (a closed HTTP
//! connection) does not interrupt an attempt between its lock and its unlock.

use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use bytes::BytesMut;
use deadpool_postgres::{HookError, Manager, ManagerConfig, Object, Pool, RecyclingMethod};
use leanfran::runtime::Nat;
use leangage::sql::{self, Tab, Val};
use leangage::{Engine, EngineError, Executed, Idempotency, Kernel, Storage};
use tokio_postgres::error::SqlState;
use tokio_postgres::tls::{MakeTlsConnect, TlsConnect};
use tokio_postgres::types::{IsNull, ToSql, Type, to_sql_checked};
use tokio_postgres::{IsolationLevel, NoTls, Row, Socket};

pub mod testing;

/// The replies of the commands run under an idempotency key, per tenant, scope and key.
const FRAMEWORK_DDL: &str = "CREATE TABLE IF NOT EXISTS leangage_idempotency (\
    tenant_id BIGINT NOT NULL, scope TEXT NOT NULL, key TEXT NOT NULL, \
    fingerprint BYTEA NOT NULL, reply BYTEA NOT NULL, \
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (tenant_id, scope, key))";
/// Adds `created_at` and its index to a `leangage_idempotency` without them. It changes nothing
/// when they exist, so only the table's owner runs its changes.
const IDEMPOTENCY_EXPIRY_DDL: &str = "DO $$ BEGIN \
    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attname = 'created_at' AND NOT attisdropped \
    AND attrelid = to_regclass(quote_ident(current_schema()) || '.leangage_idempotency')) THEN \
    ALTER TABLE leangage_idempotency ADD COLUMN created_at TIMESTAMPTZ NOT NULL DEFAULT now(); \
    END IF; \
    IF to_regclass(quote_ident(current_schema()) || '.leangage_idempotency_created_at') IS NULL THEN \
    CREATE INDEX leangage_idempotency_created_at ON leangage_idempotency (created_at); \
    END IF; END $$";
/// Each tenant's version: a transaction that writes the tenant's rows advances it by one.
const VERSION_DDL: &str = "CREATE TABLE IF NOT EXISTS leangage_version (\
    tenant_id BIGINT PRIMARY KEY, version BIGINT NOT NULL)";
const FRAMEWORK_TABLES: &[&str] = &["leangage_idempotency", "leangage_version"];
/// Whether the schema that `CREATE TABLE` writes to holds the table of this quoted name. A role
/// without `CREATE` on the schema may not run `CREATE TABLE IF NOT EXISTS` even when it does.
const TABLE_EXISTS: &str =
    "SELECT to_regclass(quote_ident(current_schema()) || '.' || $1::text) IS NOT NULL";
/// The tenant's version; no row is version 0.
const VERSION: &str = "SELECT version FROM leangage_version WHERE tenant_id = $1";
const ADVANCE: &str = "INSERT INTO leangage_version (tenant_id, version) VALUES ($1, 1) \
    ON CONFLICT (tenant_id) DO UPDATE SET version = leangage_version.version + 1 \
    RETURNING version";
/// The stored reply and whether it is younger than `$4` seconds; without `$4` it never expires.
const STORED_REPLY: &str = "SELECT fingerprint, reply, \
    $4::float8 IS NULL OR created_at > now() - make_interval(secs => $4::float8) \
    FROM leangage_idempotency WHERE tenant_id = $1 AND scope = $2 AND key = $3";
const STORE_REPLY: &str = "INSERT INTO leangage_idempotency \
    (tenant_id, scope, key, fingerprint, reply) VALUES ($1, $2, $3, $4, $5)";
const FORGET_REPLY: &str = "DELETE FROM leangage_idempotency \
    WHERE tenant_id = $1 AND scope = $2 AND key = $3";
/// Deletes a batch of the replies that are `$1` seconds old, without waiting for a request that
/// holds one of the rows.
const EXPIRE_REPLIES: &str = "DELETE FROM leangage_idempotency WHERE (tenant_id, scope, key) IN (\
    SELECT tenant_id, scope, key FROM leangage_idempotency \
    WHERE created_at <= now() - make_interval(secs => $1::float8) \
    ORDER BY created_at LIMIT 1000 FOR UPDATE SKIP LOCKED)";
/// The rows `EXPIRE_REPLIES` deletes at most.
const EXPIRE_BATCH: u64 = 1000;
/// Sets a parameter of the session.
const SET_PARAMETER: &str = "SELECT set_config($1, $2, false)";
const PING: &str = "SELECT 1";
/// Held while the tables are created, so that engines starting together do not race in
/// `CREATE TABLE`. The two-key form, whose keys never meet a tenant's lock.
const SCHEMA_LOCK: &str = "SELECT pg_advisory_lock(1819173234, 0)";
const SCHEMA_UNLOCK: &str = "SELECT pg_advisory_unlock(1819173234, 0)";
/// The tenant's lock: the tenant id as a `BIGINT`.
const TENANT_LOCK: &str = "SELECT pg_advisory_lock($1)";
const UNLOCK_ALL: &str = "SELECT pg_advisory_unlock_all()";
const BACKEND_PID: &str = "SELECT pg_backend_pid()";
const TX_INFO: &str = "SELECT pg_backend_pid(), current_setting('transaction_isolation'), \
    current_setting('transaction_read_only'), current_setting('transaction_deferrable'), \
    (SELECT virtualxid FROM pg_locks WHERE locktype = 'virtualxid' AND pid = pg_backend_pid())";
/// The roles `$1` is or can become that are a superuser, can create roles, can reach the files or
/// the programs of the server, or are the owner `$2`.
const ROLE_POWERS: &str = "SELECT rolname::text FROM pg_roles \
    WHERE pg_has_role($1::name, oid, 'MEMBER') AND (rolsuper OR rolcreaterole OR rolname = $2 \
    OR rolname IN ('pg_execute_server_program', 'pg_read_server_files', 'pg_write_server_files')) \
    ORDER BY rolname";
/// The roles `$1` is or can become that may create in the schema of the tables.
const SCHEMA_CREATORS: &str = "SELECT rolname::text FROM pg_roles \
    WHERE pg_has_role($1::name, oid, 'MEMBER') \
    AND has_schema_privilege(oid, current_schema(), 'CREATE') ORDER BY rolname";
/// The roles `$1` is or can become that may do more to the table `$2` than read and write rows.
const TABLE_POWERS: &str = "SELECT rolname::text FROM pg_roles \
    WHERE pg_has_role($1::name, oid, 'MEMBER') \
    AND has_table_privilege(oid, quote_ident(current_schema()) || '.' || $2::text, \
    'TRUNCATE, REFERENCES, TRIGGER') ORDER BY rolname";

/// How often a keyed request deletes expired replies.
const EXPIRE_EVERY: Duration = Duration::from_secs(60);
/// How long [`Engine::ready`] waits for a connection and its answer.
const READY_WITHIN: Duration = Duration::from_secs(2);
/// The longest [`Config::idempotency_ttl`]: 100 years of 365 days.
const MAX_TTL: Duration = Duration::from_secs(100 * 365 * 86_400);
/// The longest timeout PostgreSQL takes, in milliseconds.
const MAX_TIMEOUT_MS: u128 = i32::MAX as u128;

/// A point of an attempt where [`Config::hook`] is called.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Point {
    /// Before `BEGIN`, holding the tenant's advisory lock if [`Config::tenant_lock`]. Not on the
    /// read-only path.
    Locked,
    /// The version is read, and the rows unless the engine remembers the snapshot of that
    /// version; `transition` has not run.
    Loaded,
    /// The writes and the stored reply are sent, `COMMIT` is not. Not on the read-only path.
    Written,
}

/// The transaction of an attempt, as PostgreSQL reports it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TxInfo {
    pub vxid: String,
    pub isolation: String,
    pub read_only: bool,
    pub deferrable: bool,
}

/// Where an attempt is when [`Config::hook`] is called.
#[derive(Clone, Debug)]
pub struct Attempt {
    pub point: Point,
    pub tenant: u64,
    /// The process of the attempt's connection.
    pub pid: i32,
    /// From [`Point::Loaded`] on.
    pub tx: Option<TxInfo>,
}

/// Called at each [`Point`] of each attempt; the attempt waits for the future. For tests that
/// inject faults.
pub type Hook = Arc<dyn Fn(Attempt) -> Pin<Box<dyn Future<Output = ()> + Send>> + Send + Sync>;

#[derive(Clone)]
pub struct Config {
    /// Attempts of one command before [`EngineError::RetriesExhausted`].
    pub max_attempts: u32,
    /// Take the tenant's advisory lock before each write attempt. It spares retries;
    /// `SERIALIZABLE` keeps the commits serial without it.
    pub tenant_lock: bool,
    /// Tenants whose snapshot the engine remembers at once; 0 remembers none.
    pub cache_tenants: usize,
    /// How long a stored reply answers a repeat of its request, up to 100 years; `None` keeps the
    /// replies forever. The default is 24 hours.
    pub idempotency_ttl: Option<Duration>,
    /// `lock_timeout` of the pool's connections, at least a millisecond; `None` leaves the
    /// server's. A request it stops fails with [`EngineError::Database`]. It also limits the wait
    /// for the tenant's advisory lock.
    pub lock_timeout: Option<Duration>,
    /// `statement_timeout` of the pool's connections, as `lock_timeout`.
    pub statement_timeout: Option<Duration>,
    pub hook: Option<Hook>,
}

impl Default for Config {
    fn default() -> Self {
        Config {
            max_attempts: 20,
            tenant_lock: true,
            cache_tenants: 1024,
            idempotency_ttl: Some(Duration::from_secs(86_400)),
            lock_timeout: None,
            statement_timeout: None,
            hook: None,
        }
    }
}

impl Config {
    /// The session parameters of the pool's connections, or why the configuration is refused.
    fn parameters(&self) -> Result<Vec<(&'static str, String)>, String> {
        if self.max_attempts < 1 {
            return Err("max_attempts must be at least 1".to_owned());
        }
        if self
            .idempotency_ttl
            .is_some_and(|ttl| ttl.is_zero() || ttl > MAX_TTL)
        {
            return Err("idempotency_ttl must be positive and at most 100 years".to_owned());
        }
        let mut parameters = Vec::new();
        for (name, timeout) in [
            ("lock_timeout", self.lock_timeout),
            ("statement_timeout", self.statement_timeout),
        ] {
            let Some(timeout) = timeout else { continue };
            let ms = timeout.as_millis();
            if !(1..=MAX_TIMEOUT_MS).contains(&ms) {
                return Err(format!(
                    "{name} must be from 1 to {MAX_TIMEOUT_MS} milliseconds"
                ));
            }
            parameters.push((name, ms.to_string()));
        }
        Ok(parameters)
    }

    fn ttl_seconds(&self) -> Option<f64> {
        self.idempotency_ttl.map(|ttl| ttl.as_secs_f64())
    }
}

/// What the engine did, counted since it started.
#[derive(Default, Debug)]
pub struct Stats {
    pub attempts: AtomicU64,
    pub retries: AtomicU64,
    /// Accepted commands committed, on both paths.
    pub commits: AtomicU64,
    /// Requests answered with a stored reply.
    pub replays: AtomicU64,
    /// Attempts on the read-only path, also counted in `attempts`.
    pub reads: AtomicU64,
    /// Attempts that read the tenant's rows: the engine remembered no snapshot at the version
    /// they read.
    pub loads: AtomicU64,
}

/// Why an attempt ended without a decision to return.
enum Failure {
    /// The attempt did not commit.
    Postgres(tokio_postgres::Error),
    /// No connection: the attempt did not start.
    Pool(String),
    /// The connection was lost during COMMIT.
    CommitLost,
    /// Retrying cannot help.
    Final(EngineError),
}

impl From<tokio_postgres::Error> for Failure {
    fn from(e: tokio_postgres::Error) -> Self {
        Failure::Postgres(e)
    }
}

fn broken(message: &str) -> Failure {
    Failure::Final(EngineError::Broken(message.to_owned()))
}

/// SERIALIZABLE ran out of its shared memory for conflicts; PostgreSQL aborted the transaction.
fn ssi_exhausted(e: &tokio_postgres::Error) -> bool {
    e.as_db_error().is_some_and(|db| {
        *db.code() == SqlState::OUT_OF_MEMORY
            && (db.message().contains("RWConflictPool")
                || db
                    .hint()
                    .is_some_and(|h| h.contains("max_pred_locks_per_transaction")))
    })
}

impl Failure {
    fn retryable(&self, keyed: bool) -> bool {
        match self {
            Failure::Pool(_) => true,
            Failure::Postgres(e) => {
                e.is_closed()
                    || ssi_exhausted(e)
                    || e.code().is_some_and(|c| {
                        *c == SqlState::T_R_SERIALIZATION_FAILURE
                            || *c == SqlState::T_R_DEADLOCK_DETECTED
                            || *c == SqlState::ADMIN_SHUTDOWN
                            || *c == SqlState::CRASH_SHUTDOWN
                            || (keyed && *c == SqlState::UNIQUE_VIOLATION)
                    })
            }
            Failure::CommitLost => keyed,
            Failure::Final(_) => false,
        }
    }

    fn into_error(self) -> EngineError {
        match self {
            Failure::Postgres(e) => EngineError::Database(e.to_string()),
            Failure::Pool(e) => EngineError::Database(e),
            Failure::CommitLost => EngineError::CommitUnknown,
            Failure::Final(e) => e,
        }
    }
}

/// A COMMIT that failed without a server's error code, or because the server ended the
/// connection, may have committed.
fn commit_failure(e: tokio_postgres::Error) -> Failure {
    match e.code() {
        None => Failure::CommitLost,
        Some(c) if *c == SqlState::ADMIN_SHUTDOWN || *c == SqlState::CRASH_SHUTDOWN => {
            Failure::CommitLost
        }
        Some(_) => Failure::Postgres(e),
    }
}

/// A value as a parameter of the type PostgreSQL inferred for it.
struct Param<'a>(&'a Val);

impl std::fmt::Debug for Param<'_> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        self.0.fmt(f)
    }
}

impl ToSql for Param<'_> {
    fn to_sql(
        &self,
        ty: &Type,
        out: &mut BytesMut,
    ) -> Result<IsNull, Box<dyn std::error::Error + Sync + Send>> {
        match self.0 {
            Val::Int { v } if *ty == Type::INT8 => v.to_sql(ty, out),
            Val::Bool { v } if *ty == Type::BOOL => v.to_sql(ty, out),
            Val::Text { v } if *ty == Type::TEXT => v.to_sql(ty, out),
            Val::Bytes { v } if *ty == Type::BYTEA => v.as_slice().to_sql(ty, out),
            Val::Null => Ok(IsNull::Yes),
            other => Err(format!("{other:?} as a parameter of type {ty}").into()),
        }
    }

    fn accepts(_: &Type) -> bool {
        true
    }

    to_sql_checked!();
}

fn params(ps: &[Val]) -> Vec<Param<'_>> {
    ps.iter().map(Param).collect()
}

fn refs<'a>(ps: &'a [Param<'a>]) -> Vec<&'a (dyn ToSql + Sync)> {
    ps.iter().map(|p| p as &(dyn ToSql + Sync)).collect()
}

/// A row as values, by the type of each column.
fn values(row: &Row) -> Result<Vec<Val>, Failure> {
    let mut vals = Vec::with_capacity(row.len());
    for (i, column) in row.columns().iter().enumerate() {
        let ty = column.type_();
        let val = if *ty == Type::INT8 {
            row.try_get::<_, Option<i64>>(i)?.map(|v| Val::Int { v })
        } else if *ty == Type::BOOL {
            row.try_get::<_, Option<bool>>(i)?.map(|v| Val::Bool { v })
        } else if *ty == Type::TEXT {
            row.try_get::<_, Option<String>>(i)?
                .map(|v| Val::Text { v })
        } else if *ty == Type::BYTEA {
            row.try_get::<_, Option<Vec<u8>>>(i)?
                .map(|v| Val::Bytes { v })
        } else {
            return Err(broken(&format!("a column of type {ty}")));
        };
        vals.push(val.unwrap_or(Val::Null));
    }
    Ok(vals)
}

/// What `transition` decided, with the snapshot to remember if the attempt ends as it should:
/// the one the command ran on after a refusal, the one `apply` computed after an acceptance.
enum Decided<K: Kernel> {
    Refused {
        snap: K::Snapshot,
        error: K::Error,
    },
    Accepted {
        snap: K::Snapshot,
        statements: Vec<(String, Vec<Val>)>,
        reply: K::Reply,
    },
}

enum Source<S> {
    Cached(S),
    Selected(leangage::Rows),
}

/// Runs the command on the snapshot, applies the writes of an accepted command to it and
/// compiles them. A view of Lean's stays in this function, which does not wait: it may stay on
/// one thread.
fn decide<K: Storage>(
    tables: &[Tab],
    tv: i64,
    source: Source<K::Snapshot>,
    actor: &K::Principal,
    cmd: &K::Command,
) -> Result<Decided<K>, Failure> {
    let (mut snap, loaded) = match source {
        Source::Cached(snap) => (snap, None),
        Source::Selected(rows) => {
            let (snap, result) = K::load_transition(actor, rows, cmd)
                .ok_or_else(|| broken("the stored rows do not load"))?;
            (snap, Some(result))
        }
    };
    let decision = K::lend(&mut snap, |view| {
        match loaded.unwrap_or_else(|| K::transition(actor, &view, cmd)) {
            Ok((ws, reply)) => {
                let writes = K::writes(&ws);
                (K::apply(view, ws), Ok((writes, reply)))
            }
            Err(e) => (view, Err(e)),
        }
    });
    let (writes, reply) = match decision {
        Ok(accepted) => accepted,
        Err(error) => return Ok(Decided::Refused { snap, error }),
    };
    let mut statements = Vec::new();
    for write in writes {
        let (q, ps) = sql::compile(tables.to_vec(), tv, sql::plan(write))
            .ok_or_else(|| broken("a write does not compile"))?;
        statements.push((sql::render(q), ps));
    }
    Ok(Decided::Accepted {
        snap,
        statements,
        reply,
    })
}

/// A snapshot the engine remembers, with the tenant's version it stands for.
struct Remembered<S> {
    version: i64,
    snap: S,
    used: u64,
}

/// The snapshots the engine remembers, at most `capacity` tenants.
struct Cache<S> {
    capacity: usize,
    clock: u64,
    tenants: HashMap<u64, Remembered<S>>,
}

impl<S> Cache<S> {
    /// The snapshot of the tenant at `version`, which the cache no longer holds. A snapshot of
    /// an earlier version is forgotten.
    fn take(&mut self, tenant: u64, version: i64) -> Option<S> {
        let found = self.tenants.get(&tenant)?.version;
        if found > version {
            return None;
        }
        let entry = self.tenants.remove(&tenant)?;
        (found == version).then_some(entry.snap)
    }

    /// Remembers the snapshot of the tenant at `version`, unless it holds one of a later
    /// version, and forgets the tenant used least recently beyond the capacity.
    fn put(&mut self, tenant: u64, version: i64, snap: S) {
        if self.capacity == 0
            || self
                .tenants
                .get(&tenant)
                .is_some_and(|e| e.version > version)
        {
            return;
        }
        self.clock += 1;
        let used = self.clock;
        self.tenants.insert(
            tenant,
            Remembered {
                version,
                snap,
                used,
            },
        );
        if self.tenants.len() > self.capacity {
            let oldest = self
                .tenants
                .iter()
                .min_by_key(|(_, e)| e.used)
                .map(|(t, _)| *t);
            if let Some(t) = oldest {
                self.tenants.remove(&t);
            }
        }
    }
}

fn backoff(attempt: u32) -> Duration {
    let cap_us = 1000u64 << attempt.min(8);
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.subsec_nanos());
    Duration::from_micros(u64::from(nanos) % cap_us + 100)
}

fn database(e: impl std::fmt::Display) -> EngineError {
    EngineError::Database(e.to_string())
}

struct Inner<K: Kernel> {
    pool: Pool,
    tables: Vec<Tab>,
    config: Config,
    stats: Stats,
    cache: Mutex<Cache<K::Snapshot>>,
    /// When the next keyed request deletes expired replies.
    expire_at: Mutex<Instant>,
}

/// The engine: a pool of connections to one database, and the snapshots it remembers.
pub struct PgEngine<K: Kernel> {
    inner: Arc<Inner<K>>,
}

impl<K: Storage> PgEngine<K> {
    /// Opens a pool of up to `size` connections to `url` and creates the tables that do not
    /// exist, with the generated `create` of each of `K::tables()` and the framework's tables. The
    /// connections are not encrypted; see [`PgEngine::connect_tls`].
    pub async fn connect(url: &str, size: usize, config: Config) -> Result<Self, EngineError> {
        Self::connect_tls(url, size, config, NoTls).await
    }

    /// [`PgEngine::connect`] over TLS made by `tls`. `sslmode=require` in `url` refuses a server
    /// without TLS; the default `prefer` falls back to a connection that is not encrypted. `tls`
    /// decides which certificates it accepts.
    pub async fn connect_tls<T>(
        url: &str,
        size: usize,
        config: Config,
        tls: T,
    ) -> Result<Self, EngineError>
    where
        T: MakeTlsConnect<Socket> + Clone + Send + Sync + 'static,
        T::Stream: Send + Sync + 'static,
        T::TlsConnect: Send + Sync,
        <T::TlsConnect as TlsConnect<Socket>>::Future: Send,
    {
        if size < 1 {
            return Err(EngineError::Broken("size must be at least 1".to_owned()));
        }
        let parameters = config.parameters().map_err(EngineError::Broken)?;
        let tables = K::tables();
        if !sql::valid(tables.clone()) {
            return Err(EngineError::Broken("the tables are not valid".to_owned()));
        }
        let pg: tokio_postgres::Config = url.parse().map_err(database)?;
        let (client, connection) = pg.connect(tls.clone()).await.map_err(database)?;
        let task = tokio::spawn(connection);
        let created = create(&client, &tables).await;
        drop(client);
        let _ = task.await;
        created.map_err(database)?;
        let manager = Manager::from_config(
            pg,
            tls,
            ManagerConfig {
                recycling_method: RecyclingMethod::Fast,
            },
        );
        let mut pool = Pool::builder(manager).max_size(size);
        if !parameters.is_empty() {
            pool = pool.post_create(deadpool_postgres::Hook::async_fn(move |client, _| {
                let parameters = parameters.clone();
                Box::pin(async move {
                    for (name, value) in &parameters {
                        client
                            .execute(SET_PARAMETER, &[name, value])
                            .await
                            .map_err(HookError::Backend)?;
                    }
                    Ok(())
                })
            }));
        }
        let pool = pool.build().map_err(database)?;
        let cache = Mutex::new(Cache {
            capacity: config.cache_tenants,
            clock: 0,
            tenants: HashMap::new(),
        });
        Ok(PgEngine {
            inner: Arc::new(Inner {
                pool,
                tables,
                config,
                stats: Stats::default(),
                cache,
                expire_at: Mutex::new(Instant::now()),
            }),
        })
    }

    pub fn stats(&self) -> &Stats {
        &self.inner.stats
    }

    /// Connections open and idle in the pool.
    pub fn idle(&self) -> usize {
        self.inner.pool.status().available
    }

    /// Tenants whose snapshot the engine remembers.
    pub fn cached(&self) -> usize {
        self.inner.cache.lock().map_or(0, |c| c.tenants.len())
    }

    /// Deletes up to 1000 stored replies older than [`Config::idempotency_ttl`], the oldest first,
    /// and returns how many. Keyed requests call it once a minute; a job may call it until it
    /// returns 0.
    pub async fn expire_replies(&self) -> Result<u64, EngineError> {
        self.inner
            .expire_replies()
            .await
            .map_err(Failure::into_error)
    }
}

async fn create(
    client: &tokio_postgres::Client,
    tables: &[Tab],
) -> Result<(), tokio_postgres::Error> {
    client.batch_execute(SCHEMA_LOCK).await?;
    let created = async {
        let framework = [FRAMEWORK_DDL, VERSION_DDL].map(str::to_owned);
        let names = FRAMEWORK_TABLES.iter().map(|n| (*n).to_owned());
        let kernel = tables
            .iter()
            .map(|t| (t.name.clone(), sql::render(sql::create(t.clone()))));
        for (name, ddl) in names.zip(framework).chain(kernel) {
            let exists: bool = client
                .query_one(TABLE_EXISTS, &[&sql::quote(name)])
                .await?
                .get(0);
            if !exists {
                client.execute(&ddl, &[]).await?;
            }
        }
        client.batch_execute(IDEMPOTENCY_EXPIRY_DDL).await
    }
    .await;
    let unlocked = client.batch_execute(SCHEMA_UNLOCK).await;
    created?;
    unlocked
}

impl<K: Storage> Inner<K> {
    async fn expire_replies(&self) -> Result<u64, Failure> {
        let Some(ttl) = self.config.ttl_seconds() else {
            return Ok(0);
        };
        let client = self
            .pool
            .get()
            .await
            .map_err(|e| Failure::Pool(e.to_string()))?;
        let deleted = client.execute(EXPIRE_REPLIES, &[&ttl]).await;
        if deleted.is_err() {
            drop(Object::take(client));
        }
        Ok(deleted?)
    }

    /// Deletes a batch of expired replies when [`EXPIRE_EVERY`] has passed since the last one, or
    /// at once when that one was full.
    async fn expire_when_due(&self) {
        let expire_at = || self.expire_at.lock().unwrap_or_else(|e| e.into_inner());
        {
            let mut at = expire_at();
            if self.config.idempotency_ttl.is_none() || *at > Instant::now() {
                return;
            }
            *at = Instant::now() + EXPIRE_EVERY;
        }
        if matches!(self.expire_replies().await, Ok(n) if n >= EXPIRE_BATCH) {
            *expire_at() = Instant::now();
        }
    }

    async fn ready(&self) -> bool {
        let deadline = tokio::time::Instant::now() + READY_WITHIN;
        let Ok(Ok(client)) = tokio::time::timeout_at(deadline, self.pool.get()).await else {
            return false;
        };
        let answer = tokio::time::timeout_at(deadline, client.query_one(PING, &[])).await;
        let ready = matches!(answer, Ok(Ok(_)));
        if !ready {
            drop(Object::take(client));
        }
        ready
    }

    async fn fire_locked(&self, client: &Object, tenant: u64) -> Result<(), Failure> {
        let Some(hook) = &self.config.hook else {
            return Ok(());
        };
        let pid: i32 = client.query_one(BACKEND_PID, &[]).await?.get(0);
        hook(Attempt {
            point: Point::Locked,
            tenant,
            pid,
            tx: None,
        })
        .await;
        Ok(())
    }

    async fn fire(
        &self,
        tx: &deadpool_postgres::Transaction<'_>,
        point: Point,
        tenant: u64,
    ) -> Result<(), Failure> {
        let Some(hook) = &self.config.hook else {
            return Ok(());
        };
        let row = tx.query_one(TX_INFO, &[]).await?;
        let info = TxInfo {
            isolation: row.get(1),
            read_only: row.get::<_, String>(2) == "on",
            deferrable: row.get::<_, String>(3) == "on",
            vxid: row.get(4),
        };
        hook(Attempt {
            point,
            tenant,
            pid: row.get(0),
            tx: Some(info),
        })
        .await;
        Ok(())
    }

    /// Take a matching cached snapshot or read the rows for load_transition.
    async fn snapshot(
        &self,
        tx: &deadpool_postgres::Transaction<'_>,
        tenant: u64,
        tv: i64,
    ) -> Result<(i64, Source<K::Snapshot>), Failure> {
        let st = tx.prepare_cached(VERSION).await?;
        let version = match tx.query_opt(&st, &[&tv]).await? {
            Some(row) => row.try_get(0)?,
            None => 0,
        };
        let remembered = self
            .cache
            .lock()
            .ok()
            .and_then(|mut c| c.take(tenant, version));
        if let Some(snap) = remembered {
            return Ok((version, Source::Cached(snap)));
        }
        self.stats.loads.fetch_add(1, Ordering::Relaxed);
        let rows = self.load(tx, tv).await?;
        Ok((version, Source::Selected(rows)))
    }

    fn remember(&self, tenant: u64, version: i64, snap: K::Snapshot) {
        if let Ok(mut c) = self.cache.lock() {
            c.put(tenant, version, snap);
        }
    }

    /// The rows of every table for the tenant, by the generated `select`.
    async fn load(
        &self,
        tx: &deadpool_postgres::Transaction<'_>,
        tv: i64,
    ) -> Result<Vec<Vec<Vec<Val>>>, Failure> {
        let mut all = Vec::with_capacity(self.tables.len());
        for t in 0..self.tables.len() {
            let (q, ps) = sql::select(self.tables.clone(), tv, Nat::from(t), None)
                .ok_or_else(|| broken("a table has no SELECT"))?;
            let st = tx.prepare_cached(&sql::render(q)).await?;
            let ps = params(&ps);
            let rows = tx.query(&st, &refs(&ps)).await?;
            all.push(rows.iter().map(values).collect::<Result<Vec<_>, _>>()?);
        }
        Ok(all)
    }

    async fn run(
        &self,
        actor: K::Principal,
        cmd: K::Command,
        idem: Option<Idempotency>,
    ) -> Executed<K> {
        let read = idem.is_none() && K::read_only(&cmd);
        let keyed = idem.is_some();
        if keyed {
            self.expire_when_due().await;
        }
        for attempt in 0..self.config.max_attempts {
            self.stats.attempts.fetch_add(1, Ordering::Relaxed);
            let result = if read {
                self.stats.reads.fetch_add(1, Ordering::Relaxed);
                self.read_attempt(&actor, &cmd).await
            } else {
                self.write_attempt(&actor, &cmd, idem.as_ref()).await
            };
            match result {
                Ok(decided) => return Ok(decided),
                Err(f) if f.retryable(keyed) => {
                    self.stats.retries.fetch_add(1, Ordering::Relaxed);
                    tokio::time::sleep(backoff(attempt)).await;
                }
                Err(f) => return Err(f.into_error()),
            }
        }
        Err(EngineError::RetriesExhausted)
    }

    /// One attempt on a connection of its own, returned to the pool only when it ended
    /// without a failure and holds no advisory lock.
    async fn write_attempt(
        &self,
        actor: &K::Principal,
        cmd: &K::Command,
        idem: Option<&Idempotency>,
    ) -> Result<Result<K::Reply, K::Error>, Failure> {
        let tenant = K::tenant(actor);
        let tv = tenant as i64;
        let mut client = self
            .pool
            .get()
            .await
            .map_err(|e| Failure::Pool(e.to_string()))?;
        let mut result = Ok(());
        if self.config.tenant_lock {
            result = client
                .execute(TENANT_LOCK, &[&tv])
                .await
                .map(|_| ())
                .map_err(Failure::from);
        }
        let result = match result {
            Ok(()) => match self.fire_locked(&client, tenant).await {
                Ok(()) => self.transact(&mut client, actor, cmd, idem, tv).await,
                Err(f) => Err(f),
            },
            Err(f) => Err(f),
        };
        let unlocked = !self.config.tenant_lock || client.execute(UNLOCK_ALL, &[]).await.is_ok();
        if result.is_err() || !unlocked {
            drop(Object::take(client));
        }
        result
    }

    async fn transact(
        &self,
        client: &mut Object,
        actor: &K::Principal,
        cmd: &K::Command,
        idem: Option<&Idempotency>,
        tv: i64,
    ) -> Result<Result<K::Reply, K::Error>, Failure> {
        let tenant = K::tenant(actor);
        let tx = client
            .build_transaction()
            .isolation_level(IsolationLevel::Serializable)
            .start()
            .await?;
        let mut expired = false;
        if let Some(idem) = idem {
            let st = tx.prepare_cached(STORED_REPLY).await?;
            let ttl = self.config.ttl_seconds();
            let row = tx
                .query_opt(&st, &[&tv, &idem.scope, &idem.key, &ttl])
                .await?;
            expired = match &row {
                Some(row) => !row.try_get::<_, bool>(2)?,
                None => false,
            };
            if let Some(row) = row.filter(|_| !expired) {
                let fingerprint: Vec<u8> = row.try_get(0)?;
                if fingerprint != idem.fingerprint {
                    tx.rollback().await?;
                    return Err(Failure::Final(EngineError::IdempotencyConflict));
                }
                let bytes: Vec<u8> = row.try_get(1)?;
                let reply = K::decode_reply(&bytes)
                    .ok_or_else(|| broken("a stored reply does not decode"))?;
                tx.rollback().await?;
                self.stats.replays.fetch_add(1, Ordering::Relaxed);
                return Ok(Ok(reply));
            }
        }
        let (version, snap) = self.snapshot(&tx, tenant, tv).await?;
        self.fire(&tx, Point::Loaded, tenant).await?;
        let (snap, statements, reply) = match decide::<K>(&self.tables, tv, snap, actor, cmd)? {
            Decided::Refused { snap, error } => {
                self.remember(tenant, version, snap);
                tx.rollback().await?;
                return Ok(Err(error));
            }
            Decided::Accepted {
                snap,
                statements,
                reply,
            } => (snap, statements, reply),
        };
        for (text, ps) in &statements {
            let st = tx.prepare_cached(text).await?;
            let ps = params(ps);
            tx.execute(&st, &refs(&ps)).await?;
        }
        let version = if statements.is_empty() {
            version
        } else {
            let st = tx.prepare_cached(ADVANCE).await?;
            tx.query_one(&st, &[&tv]).await?.try_get(0)?
        };
        if let Some(idem) = idem {
            if expired {
                let st = tx.prepare_cached(FORGET_REPLY).await?;
                tx.execute(&st, &[&tv, &idem.scope, &idem.key]).await?;
            }
            let st = tx.prepare_cached(STORE_REPLY).await?;
            let bytes = K::encode_reply(&reply);
            tx.execute(
                &st,
                &[&tv, &idem.scope, &idem.key, &idem.fingerprint, &bytes],
            )
            .await?;
        }
        self.fire(&tx, Point::Written, tenant).await?;
        tx.commit().await.map_err(commit_failure)?;
        self.remember(tenant, version, snap);
        self.stats.commits.fetch_add(1, Ordering::Relaxed);
        Ok(Ok(reply))
    }

    async fn read_attempt(
        &self,
        actor: &K::Principal,
        cmd: &K::Command,
    ) -> Result<Result<K::Reply, K::Error>, Failure> {
        let tenant = K::tenant(actor);
        let tv = tenant as i64;
        let mut client = self
            .pool
            .get()
            .await
            .map_err(|e| Failure::Pool(e.to_string()))?;
        let result = self.read_transact(&mut client, actor, cmd, tv).await;
        if result.is_err() {
            drop(Object::take(client));
        }
        result
    }

    async fn read_transact(
        &self,
        client: &mut Object,
        actor: &K::Principal,
        cmd: &K::Command,
        tv: i64,
    ) -> Result<Result<K::Reply, K::Error>, Failure> {
        let tx = client
            .build_transaction()
            .isolation_level(IsolationLevel::Serializable)
            .read_only(true)
            .deferrable(true)
            .start()
            .await?;
        let tenant = K::tenant(actor);
        let (version, snap) = self.snapshot(&tx, tenant, tv).await?;
        self.fire(&tx, Point::Loaded, tenant).await?;
        match decide::<K>(&self.tables, tv, snap, actor, cmd)? {
            Decided::Refused { snap, error } => {
                self.remember(tenant, version, snap);
                tx.rollback().await?;
                Ok(Err(error))
            }
            Decided::Accepted {
                snap,
                statements,
                reply,
            } => {
                if !statements.is_empty() {
                    tx.rollback().await?;
                    return Err(broken("a read-only command wrote"));
                }
                self.remember(tenant, version, snap);
                tx.commit().await?;
                self.stats.commits.fetch_add(1, Ordering::Relaxed);
                Ok(Ok(reply))
            }
        }
    }
}

impl<K: Storage> Engine<K> for PgEngine<K>
where
    K::Principal: Sync,
    K::Command: Sync,
{
    async fn execute(
        &self,
        actor: K::Principal,
        cmd: K::Command,
        idempotency: Option<Idempotency>,
    ) -> Executed<K> {
        let inner = self.inner.clone();
        let task = tokio::spawn(async move { inner.run(actor, cmd, idempotency).await });
        task.await
            .unwrap_or_else(|e| Err(EngineError::Broken(format!("the request failed: {e}"))))
    }

    /// Whether the database answers within 2 seconds on a connection of the pool.
    async fn ready(&self) -> bool {
        self.inner.ready().await
    }
}

fn role(name: &str) -> Result<&str, EngineError> {
    let mut chars = name.chars();
    let first = chars
        .next()
        .is_some_and(|c| c.is_ascii_lowercase() || c == '_');
    if first
        && name.len() <= 63
        && chars.all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '_')
    {
        Ok(name)
    } else {
        Err(EngineError::Broken(format!(
            "the role name {name:?} is not [a-z_][a-z0-9_]*"
        )))
    }
}

/// Run by an administrator of the database: creates the tables of `K` and the framework's
/// tables, makes `owner` own them, and lets `engine_role` read and write their rows and nothing
/// else: it cannot alter, drop or truncate them, nor create anything in their schema. `owner` is
/// created without the right to log in if it does not exist. `engine_role` must exist; it is refused
/// when it is or can become (by membership in other roles) a superuser, a role that creates roles or
/// reaches the server's files, or `owner`. `PUBLIC` loses `CREATE` on the schema, and `lockdown`
/// fails when a role `engine_role` can become keeps more than it should. It can run again, also on
/// the tables of an earlier release.
pub async fn lockdown<K: Storage>(
    admin_url: &str,
    owner: &str,
    engine_role: &str,
) -> Result<(), EngineError> {
    lockdown_tls::<K, _>(admin_url, owner, engine_role, NoTls).await
}

/// The first column of the rows, separated by commas; `None` without rows.
fn listed(rows: &[Row]) -> Option<String> {
    let names: Vec<String> = rows.iter().map(|r| r.get(0)).collect();
    (!names.is_empty()).then(|| names.join(", "))
}

/// [`lockdown`] over TLS made by `tls`, as [`PgEngine::connect_tls`].
pub async fn lockdown_tls<K: Storage, T>(
    admin_url: &str,
    owner: &str,
    engine_role: &str,
    tls: T,
) -> Result<(), EngineError>
where
    T: MakeTlsConnect<Socket>,
    T::Stream: Send + 'static,
{
    let (owner, engine) = (role(owner)?, role(engine_role)?);
    if owner == engine {
        return Err(EngineError::Broken(
            "the owner and the engine's role must differ".to_owned(),
        ));
    }
    let tables = K::tables();
    if !sql::valid(tables.clone()) {
        return Err(EngineError::Broken("the tables are not valid".to_owned()));
    }
    let (admin, connection) = tokio_postgres::connect(admin_url, tls)
        .await
        .map_err(database)?;
    let task = tokio::spawn(connection);
    let result: Result<Result<(), String>, tokio_postgres::Error> = async {
        let engine_row = admin
            .query_opt(
                "SELECT rolsuper FROM pg_roles WHERE rolname = $1",
                &[&engine],
            )
            .await?;
        match engine_row.map(|r| r.get::<_, bool>(0)) {
            None => return Ok(Err(format!("the role {engine} does not exist"))),
            Some(true) => return Ok(Err(format!("the role {engine} is a superuser"))),
            Some(false) => {}
        }
        let powers = admin.query(ROLE_POWERS, &[&engine, &owner]).await?;
        if let Some(names) = listed(&powers) {
            return Ok(Err(format!(
                "the role {engine} has the powers of {names}, which can change the tables"
            )));
        }
        admin
            .batch_execute(&format!(
                "DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{owner}') \
                 THEN CREATE ROLE \"{owner}\" NOLOGIN; END IF; END $$"
            ))
            .await?;
        let login: bool = admin
            .query_one(
                "SELECT rolcanlogin FROM pg_roles WHERE rolname = $1",
                &[&owner],
            )
            .await?
            .get(0);
        if login {
            return Ok(Err(format!("the role {owner} can log in")));
        }
        create(&admin, &tables).await?;
        let names = FRAMEWORK_TABLES
            .iter()
            .map(|n| (*n).to_owned())
            .chain(tables.iter().map(|t| t.name.clone()));
        let quoted: Vec<String> = names.map(sql::quote).collect();
        for q in &quoted {
            admin
                .batch_execute(&format!(
                    "ALTER TABLE {q} OWNER TO \"{owner}\"; REVOKE ALL ON {q} FROM PUBLIC; \
                     REVOKE ALL ON {q} FROM \"{engine}\"; \
                     GRANT SELECT, INSERT, UPDATE, DELETE ON {q} TO \"{engine}\""
                ))
                .await?;
        }
        admin
            .batch_execute(&format!(
                "DO $$ BEGIN \
                 EXECUTE format('REVOKE CREATE ON SCHEMA %I FROM PUBLIC, %I', \
                 current_schema(), '{engine}'); \
                 EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', \
                 current_schema(), '{engine}'); END $$"
            ))
            .await?;
        let creators = admin.query(SCHEMA_CREATORS, &[&engine]).await?;
        if let Some(names) = listed(&creators) {
            return Ok(Err(format!(
                "the role {engine} can create in the schema as {names}"
            )));
        }
        for q in &quoted {
            let powers = admin.query(TABLE_POWERS, &[&engine, q]).await?;
            if let Some(names) = listed(&powers) {
                return Ok(Err(format!(
                    "the role {engine} can truncate, reference or put triggers on {q} as {names}"
                )));
            }
        }
        Ok(Ok(()))
    }
    .await;
    drop(admin);
    let _ = task.await;
    match result {
        Ok(Ok(())) => Ok(()),
        Ok(Err(message)) => Err(EngineError::Broken(message)),
        Err(e) => Err(database(e)),
    }
}
