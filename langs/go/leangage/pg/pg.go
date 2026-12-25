// Package pg is an engine that stores each tenant's snapshot in PostgreSQL, as
// `Leangage.Storage.Stored` describes. It is trusted: no theorem covers this package.
//
// At start it creates the kernel's tables that do not exist with the statements of the generated
// Create and Render. Each command runs in one SERIALIZABLE transaction: it reads the tenant's version, takes
// the snapshot it remembers for that version or else reads the tenant's rows with the generated
// Select of every table. A service can combine Load and Transition in LoadTransition on a
// cache miss. The engine sends the statements Compile makes of the Plan of each write. The only
// other statements are the constant ones of this file: the transaction control, the advisory
// locks, and the framework's tables leangage_idempotency and leangage_version. They are the
// statements of the Rust engine `langs/rust/leangage-pg`, so the two engines share a database.
//
// The contract (the engine's side of `Storage.Stored`):
//
//  1. One attempt reads one tenant, calls Transition, writes and commits in one SERIALIZABLE
//     transaction.
//  2. A retry opens a new transaction, reads the tenant again (item 8) and calls Transition again.
//     An attempt is retried after a lost connection, SQLSTATE 40001, 40P01, 57P01, 57P02 or 53200
//     from a full table of serializable conflicts, and, with an idempotency key, 23505 and a lost
//     COMMIT; at most [Config.MaxAttempts] attempts, 20 by default.
//  3. A refused command rolls back and writes no row.
//  4. The app's writes and the reply stored under an idempotency key commit in one transaction.
//  5. The tenant's advisory lock is taken before BEGIN and released before the connection
//     returns to the pool; a connection that fails to release it is closed.
//  6. A command ReadOnly accepts runs in a SERIALIZABLE READ ONLY DEFERRABLE transaction,
//     without the advisory lock and without an idempotency key (a keyed request takes the write
//     path), and fails if its write set stores a row.
//  7. A request without an idempotency key whose connection is lost during COMMIT, or whose
//     COMMIT fails with 57P01 or 57P02, fails with [leangage.ErrCommitUnknown].
//  8. A transaction whose write set stores a row advances the tenant's row of leangage_version by
//     one (from 0 when it has none). An attempt reads that row first and runs the command on the
//     snapshot the engine remembers for the tenant at that version, or, when it remembers none, on
//     the snapshot Load builds of the rows it reads. After a commit the engine remembers the
//     snapshot Apply computed, at the version the transaction left; after a refusal, and on the
//     read-only path, the snapshot the command ran on; after any other end of the attempt, a COMMIT
//     of unknown outcome included, it drops the snapshot the attempt held. It remembers at most
//     [Config.CacheTenants] tenants, each in a [leanfran.Region] of its own, and forgets the one it
//     used least recently; it releases every snapshot it forgets.
//  9. A stored reply answers a repeat for [Config.IdempotencyTTL], by the database's clock.
//     Afterwards the key is new: the transaction of an accepted command replaces the row. Before a
//     keyed request, at most once a minute, the engine deletes up to 1000 expired rows of any
//     tenant in a transaction of its own, whose failure no request sees.
//
// Execute takes no context: every attempt runs on the caller's goroutine to its end, so a caller
// that stops waiting (a closed HTTP connection) does not interrupt an attempt between its lock
// and its unlock. The pool and the connections stay inside this package.
package pg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/sql"
)

// The replies of the commands run under an idempotency key, per tenant, scope and key.
const frameworkDDL = "CREATE TABLE IF NOT EXISTS leangage_idempotency (" +
	"tenant_id BIGINT NOT NULL, scope TEXT NOT NULL, key TEXT NOT NULL, " +
	"fingerprint BYTEA NOT NULL, reply BYTEA NOT NULL, " +
	"created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (tenant_id, scope, key))"

// Adds created_at and its index to a leangage_idempotency without them. It changes nothing when
// they exist, so only the table's owner runs its changes.
const idempotencyExpiryDDL = "DO $$ BEGIN " +
	"IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attname = 'created_at' AND NOT attisdropped " +
	"AND attrelid = to_regclass(quote_ident(current_schema()) || '.leangage_idempotency')) THEN " +
	"ALTER TABLE leangage_idempotency ADD COLUMN created_at TIMESTAMPTZ NOT NULL DEFAULT now(); " +
	"END IF; " +
	"IF to_regclass(quote_ident(current_schema()) || '.leangage_idempotency_created_at') IS NULL THEN " +
	"CREATE INDEX leangage_idempotency_created_at ON leangage_idempotency (created_at); " +
	"END IF; END $$"

// Each tenant's version: a transaction that writes the tenant's rows advances it by one.
const versionDDL = "CREATE TABLE IF NOT EXISTS leangage_version (" +
	"tenant_id BIGINT PRIMARY KEY, version BIGINT NOT NULL)"

var frameworkTables = []string{"leangage_idempotency", "leangage_version"}

const (
	// The tenant's version; no row is version 0.
	versionQuery = "SELECT version FROM leangage_version WHERE tenant_id = $1"
	advance      = "INSERT INTO leangage_version (tenant_id, version) VALUES ($1, 1) " +
		"ON CONFLICT (tenant_id) DO UPDATE SET version = leangage_version.version + 1 " +
		"RETURNING version"

	// The stored reply and whether it is younger than $4 seconds; without $4 it never expires.
	storedReply = "SELECT fingerprint, reply, " +
		"$4::float8 IS NULL OR created_at > now() - make_interval(secs => $4::float8) " +
		"FROM leangage_idempotency WHERE tenant_id = $1 AND scope = $2 AND key = $3"
	storeReply = "INSERT INTO leangage_idempotency " +
		"(tenant_id, scope, key, fingerprint, reply) VALUES ($1, $2, $3, $4, $5)"
	forgetReply = "DELETE FROM leangage_idempotency WHERE tenant_id = $1 AND scope = $2 AND key = $3"
	// Deletes a batch of the replies that are $1 seconds old, without waiting for a request that
	// holds one of the rows.
	expireReplies = "DELETE FROM leangage_idempotency WHERE (tenant_id, scope, key) IN (" +
		"SELECT tenant_id, scope, key FROM leangage_idempotency " +
		"WHERE created_at <= now() - make_interval(secs => $1::float8) " +
		"ORDER BY created_at LIMIT 1000 FOR UPDATE SKIP LOCKED)"
	// The rows expireReplies deletes at most.
	expireBatch = 1000
	// Sets a parameter of the session.
	setParameter = "SELECT set_config($1, $2, false)"
	ping         = "SELECT 1"
	// Whether the schema that CREATE TABLE writes to holds the table of this quoted name. A role
	// without CREATE on the schema may not run CREATE TABLE IF NOT EXISTS even when it does.
	tableExists = "SELECT to_regclass(quote_ident(current_schema()) || '.' || $1::text) IS NOT NULL"
	// Held while the tables are created, so that engines starting together do not race in
	// CREATE TABLE. The two-key form, whose keys never meet a tenant's lock.
	schemaLock   = "SELECT pg_advisory_lock(1819173234, 0)"
	schemaUnlock = "SELECT pg_advisory_unlock(1819173234, 0)"
	// The tenant's lock: the tenant id as a BIGINT.
	tenantLock = "SELECT pg_advisory_lock($1)"
	unlockAll  = "SELECT pg_advisory_unlock_all()"
	backendPid = "SELECT pg_backend_pid()"
	txInfo     = "SELECT pg_backend_pid(), current_setting('transaction_isolation'), " +
		"current_setting('transaction_read_only'), current_setting('transaction_deferrable'), " +
		"(SELECT virtualxid FROM pg_locks WHERE locktype = 'virtualxid' AND pid = pg_backend_pid())"
	// The roles $1 is or can become that are a superuser, can create roles, can reach the files or
	// the programs of the server, or are the owner $2.
	rolePowers = "SELECT rolname::text FROM pg_roles " +
		"WHERE pg_has_role($1::name, oid, 'MEMBER') AND (rolsuper OR rolcreaterole OR rolname = $2 " +
		"OR rolname IN ('pg_execute_server_program', 'pg_read_server_files', 'pg_write_server_files')) " +
		"ORDER BY rolname"
	// The roles $1 is or can become that may create in the schema of the tables.
	schemaCreators = "SELECT rolname::text FROM pg_roles " +
		"WHERE pg_has_role($1::name, oid, 'MEMBER') " +
		"AND has_schema_privilege(oid, current_schema(), 'CREATE') ORDER BY rolname"
	// The roles $1 is or can become that may do more to the table $2 than read and write rows.
	tablePowers = "SELECT rolname::text FROM pg_roles " +
		"WHERE pg_has_role($1::name, oid, 'MEMBER') " +
		"AND has_table_privilege(oid, quote_ident(current_schema()) || '.' || $2::text, " +
		"'TRUNCATE, REFERENCES, TRIGGER') ORDER BY rolname"
	beginWrite = "START TRANSACTION ISOLATION LEVEL SERIALIZABLE"
	beginRead  = "START TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY, DEFERRABLE"
	commit     = "COMMIT"
	rollback   = "ROLLBACK"
)

const (
	// expireEvery is how often a keyed request deletes expired replies.
	expireEvery = time.Minute
	// readyWithin is how long Ready waits for a connection and its answer.
	readyWithin = 2 * time.Second
	// maxTTL is the longest [Config.IdempotencyTTL]: 100 years of 365 days.
	maxTTL = 100 * 365 * 24 * time.Hour
	// maxTimeout is the longest timeout PostgreSQL takes.
	maxTimeout = math.MaxInt32 * time.Millisecond
)

// Point is a point of an attempt where [Config.Hook] is called.
type Point int

const (
	// Locked is before BEGIN, holding the tenant's advisory lock if [Config.TenantLock]. Not on
	// the read-only path.
	Locked Point = iota
	// Loaded: the version is read, and the rows unless the engine remembers the snapshot of that
	// version; Transition has not run.
	Loaded
	// Written: the writes and the stored reply are sent, COMMIT is not. Not on the read-only
	// path.
	Written
)

func (p Point) String() string {
	switch p {
	case Locked:
		return "Locked"
	case Loaded:
		return "Loaded"
	case Written:
		return "Written"
	}
	return fmt.Sprintf("Point(%d)", int(p))
}

// TxInfo is the transaction of an attempt, as PostgreSQL reports it.
type TxInfo struct {
	Vxid       string
	Isolation  string
	ReadOnly   bool
	Deferrable bool
}

// Attempt is where an attempt is when [Config.Hook] is called.
type Attempt struct {
	Point  Point
	Tenant uint64
	// Pid is the process of the attempt's connection.
	Pid int32
	// Tx is set from [Loaded] on.
	Tx *TxInfo
}

// Hook is called at each [Point] of each attempt, which waits for it to return. For tests that
// inject faults.
type Hook func(Attempt)

type Config struct {
	// MaxAttempts is the number of attempts of one command before
	// [leangage.ErrRetriesExhausted].
	MaxAttempts int
	// TenantLock takes the tenant's advisory lock before each write attempt. It spares retries;
	// SERIALIZABLE keeps the commits serial without it.
	TenantLock bool
	// CacheTenants is the number of tenants whose snapshot the engine remembers at once; 0
	// remembers none.
	CacheTenants int
	// IdempotencyTTL is how long a stored reply answers a repeat of its request, up to 100 years; 0
	// keeps the replies forever.
	IdempotencyTTL time.Duration
	// LockTimeout is lock_timeout of the pool's connections, at least a millisecond; 0 leaves the
	// server's. A request it stops fails with [leangage.ErrDatabase]. It also limits the wait for
	// the tenant's advisory lock.
	LockTimeout time.Duration
	// StatementTimeout is statement_timeout of the pool's connections, as LockTimeout.
	StatementTimeout time.Duration
	Hook             Hook
}

// DefaultConfig is 20 attempts with the tenant's lock, 1024 tenants remembered, replies kept for 24
// hours, the server's timeouts and no hook.
func DefaultConfig() Config {
	return Config{MaxAttempts: 20, TenantLock: true, CacheTenants: 1024, IdempotencyTTL: 24 * time.Hour}
}

// parameters are the session parameters of the pool's connections, a name and a value each, or
// why the configuration is refused.
func (c Config) parameters() ([][2]string, error) {
	refused := func(why string) ([][2]string, error) {
		return nil, fmt.Errorf("%w: %s", leangage.ErrBroken, why)
	}
	switch {
	case c.MaxAttempts < 1:
		return refused("max attempts must be at least 1")
	case c.CacheTenants < 0:
		return refused("cache tenants must be nonnegative")
	case c.IdempotencyTTL < 0 || c.IdempotencyTTL > maxTTL:
		return refused("idempotency TTL must be from 0 to 100 years")
	}
	var parameters [][2]string
	for _, p := range []struct {
		name    string
		timeout time.Duration
	}{{"lock_timeout", c.LockTimeout}, {"statement_timeout", c.StatementTimeout}} {
		if p.timeout == 0 {
			continue
		}
		if p.timeout < time.Millisecond || p.timeout > maxTimeout {
			return refused(fmt.Sprintf("%s must be from 1 to %d milliseconds", p.name, math.MaxInt32))
		}
		parameters = append(parameters, [2]string{p.name, strconv.FormatInt(p.timeout.Milliseconds(), 10)})
	}
	return parameters, nil
}

// ttlSeconds is IdempotencyTTL as a parameter; nil keeps the replies forever.
func (c Config) ttlSeconds() *float64 {
	if c.IdempotencyTTL == 0 {
		return nil
	}
	seconds := c.IdempotencyTTL.Seconds()
	return &seconds
}

// Stats is what the engine did, counted since it started.
type Stats struct {
	Attempts uint64
	Retries  uint64
	// Commits are the accepted commands committed, on both paths.
	Commits uint64
	// Replays are the requests answered with a stored reply.
	Replays uint64
	// Reads are the attempts on the read-only path, also counted in Attempts.
	Reads uint64
	// Loads are the attempts that read the tenant's rows: the engine remembered no snapshot at
	// the version they read.
	Loads uint64
}

type stats struct {
	attempts, retries, commits, replays, reads, loads atomic.Uint64
}

type failureKind int

const (
	// The attempt did not commit.
	failPostgres failureKind = iota
	// The connection was lost before COMMIT: the attempt did not commit.
	failLost
	// No connection: the attempt did not start.
	failPool
	// The connection was lost during COMMIT.
	failCommitLost
	// Retrying cannot help.
	failFinal
)

// failure is why an attempt ended without a decision to return.
type failure struct {
	kind failureKind
	err  error
}

func broken(message string) *failure {
	return &failure{failFinal, fmt.Errorf("%w: %s", leangage.ErrBroken, message)}
}

func code(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// ssiExhausted: SERIALIZABLE ran out of its shared memory for conflicts; PostgreSQL aborted the
// transaction.
func ssiExhausted(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "53200" &&
		(bytes.Contains([]byte(pgErr.Message), []byte("RWConflictPool")) ||
			bytes.Contains([]byte(pgErr.Hint), []byte("max_pred_locks_per_transaction")))
}

// lost is the failure of a statement on c: a lost connection if c closed without a server's
// error code, else the database's.
func lost(c *pgxpool.Conn, err error) *failure {
	if code(err) == "" && c.Conn().IsClosed() {
		return &failure{failLost, err}
	}
	return &failure{failPostgres, err}
}

// commitFailure: a COMMIT that failed without a server's error code, or because the server
// ended the connection, may have committed.
func commitFailure(err error) *failure {
	switch code(err) {
	case "", "57P01", "57P02":
		return &failure{failCommitLost, err}
	}
	return &failure{failPostgres, err}
}

func (f *failure) retryable(keyed bool) bool {
	switch f.kind {
	case failPool, failLost:
		return true
	case failPostgres:
		switch code(f.err) {
		case "40001", "40P01", "57P01", "57P02":
			return true
		case "23505":
			return keyed
		}
		return ssiExhausted(f.err)
	case failCommitLost:
		return keyed
	}
	return false
}

func (f *failure) engineError() error {
	switch f.kind {
	case failCommitLost:
		return leangage.ErrCommitUnknown
	case failFinal:
		return f.err
	}
	return fmt.Errorf("%w: %w", leangage.ErrDatabase, f.err)
}

func database(err error) error {
	return fmt.Errorf("%w: %w", leangage.ErrDatabase, err)
}

// nonNil is b, or an empty slice for nil, which pgx would send as NULL.
func nonNil(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// arguments are the values as parameters of the types PostgreSQL inferred for them.
func arguments(types *pgtype.Map, oids []uint32, vals []sql.Val) ([]any, error) {
	if len(oids) != len(vals) {
		return nil, fmt.Errorf("%d values for %d parameters", len(vals), len(oids))
	}
	args := make([]any, len(vals))
	for i, val := range vals {
		oid := oids[i]
		switch v := val.(type) {
		case sql.ValInt:
			if oid == pgtype.Int8OID {
				args[i] = v.V
				continue
			}
		case sql.ValBool:
			if oid == pgtype.BoolOID {
				args[i] = v.V
				continue
			}
		case sql.ValText:
			if oid == pgtype.TextOID {
				args[i] = v.V
				continue
			}
		case sql.ValBytes:
			if oid == pgtype.ByteaOID {
				args[i] = nonNil(v.V)
				continue
			}
		case sql.ValNull:
			args[i] = nil
			continue
		}
		return nil, fmt.Errorf("%#v as a parameter of type %s", val, typeName(types, oid))
	}
	return args, nil
}

func typeName(types *pgtype.Map, oid uint32) string {
	if t, ok := types.TypeForOID(oid); ok {
		return t.Name
	}
	return fmt.Sprintf("oid %d", oid)
}

// values is a row as values, by the type of each column.
func values(types *pgtype.Map, fields []pgconn.FieldDescription, row []any) ([]sql.Val, *failure) {
	vals := make([]sql.Val, len(row))
	for i, field := range fields {
		if row[i] == nil {
			vals[i] = sql.ValNull{}
			continue
		}
		var val sql.Val
		switch v := row[i].(type) {
		case int64:
			if field.DataTypeOID == pgtype.Int8OID {
				val = sql.ValInt{V: v}
			}
		case bool:
			if field.DataTypeOID == pgtype.BoolOID {
				val = sql.ValBool{V: v}
			}
		case string:
			if field.DataTypeOID == pgtype.TextOID {
				val = sql.ValText{V: v}
			}
		case []byte:
			if field.DataTypeOID == pgtype.ByteaOID {
				val = sql.ValBytes{V: v}
			}
		}
		if val == nil {
			return nil, broken("a column of type " + typeName(types, field.DataTypeOID))
		}
		vals[i] = val
	}
	return vals, nil
}

type statement struct {
	text   string
	params []sql.Val
}

// decision is what Transition decided, with the statements that store an accepted command's
// writes.
type decision[Reply, Error any] struct {
	refusal    *Error
	statements []statement
	reply      Reply
}

// remembered is a tenant's snapshot in a region of its own, with the tenant's version it stands
// for. An attempt that takes it out of the cache owns it until it puts it back or releases it.
type remembered[Snapshot any] struct {
	version int64
	region  *leanfran.Region
	snap    Snapshot
	used    uint64
}

// cache is the snapshots the engine remembers, at most capacity tenants.
type cache[Snapshot any] struct {
	mu       sync.Mutex
	capacity int
	clock    uint64
	tenants  map[uint64]*remembered[Snapshot]
}

// take is the tenant's snapshot at version, which the cache no longer holds, and a snapshot of
// an earlier version it forgot, for the caller to release.
func (c *cache[Snapshot]) take(tenant uint64, version int64) (found, forgot *remembered[Snapshot]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.tenants[tenant]
	if !ok || r.version > version {
		return nil, nil
	}
	delete(c.tenants, tenant)
	if r.version == version {
		return r, nil
	}
	return nil, r
}

// put remembers r, unless the cache holds a later version of the tenant, and forgets the tenant
// used least recently beyond the capacity. It returns the snapshots it does not hold, for the
// caller to release.
func (c *cache[Snapshot]) put(tenant uint64, r *remembered[Snapshot]) []*remembered[Snapshot] {
	c.mu.Lock()
	defer c.mu.Unlock()
	old, ok := c.tenants[tenant]
	if c.capacity <= 0 || ok && old.version > r.version {
		return []*remembered[Snapshot]{r}
	}
	var forgot []*remembered[Snapshot]
	if ok {
		forgot = append(forgot, old)
	}
	c.clock++
	r.used = c.clock
	c.tenants[tenant] = r
	if len(c.tenants) > c.capacity {
		var oldest *remembered[Snapshot]
		var at uint64
		for t, e := range c.tenants {
			if oldest == nil || e.used < oldest.used {
				oldest, at = e, t
			}
		}
		delete(c.tenants, at)
		forgot = append(forgot, oldest)
	}
	return forgot
}

// drain is every snapshot the cache holds, which it forgets.
func (c *cache[Snapshot]) drain() []*remembered[Snapshot] {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := make([]*remembered[Snapshot], 0, len(c.tenants))
	for t, r := range c.tenants {
		all = append(all, r)
		delete(c.tenants, t)
	}
	return all
}

func backoff(attempt int) time.Duration {
	limit := int64(1000) << min(attempt, 8)
	return time.Duration(rand.Int64N(limit)+100) * time.Microsecond
}

// Engine is a pool of connections to one database.
type Engine[Principal, Snapshot, Command, WriteSet, Reply, Error any] struct {
	storage leangage.Storage[Principal, Snapshot, Command, WriteSet, Reply, Error]
	pool    *pgxpool.Pool
	tables  []sql.Tab
	config  Config
	stats   stats
	cache   *cache[Snapshot]
	// expireAt is when the next keyed request deletes expired replies, guarded by expireMu.
	expireMu sync.Mutex
	expireAt time.Time
}

var background = context.Background()

func render(q sql.Sql) (string, error) {
	return sql.Render(q)
}

func valid(tables []sql.Tab) bool {
	ok, err := sql.Valid(tables)
	return err == nil && ok
}

// createMissing runs ddl unless the table exists.
func createMissing(conn *pgx.Conn, name, ddl string) error {
	quoted, err := sql.Quote(name)
	if err != nil {
		return err
	}
	var exists bool
	if err := conn.QueryRow(background, tableExists, quoted).Scan(&exists); err != nil || exists {
		return err
	}
	_, err = conn.Exec(background, ddl)
	return err
}

// create runs the generated Create of each table that does not exist and creates or updates the
// framework's tables, under the schema's lock.
func create(conn *pgx.Conn, tables []sql.Tab) error {
	if _, err := conn.Exec(background, schemaLock); err != nil {
		return err
	}
	created := func() error {
		for i, ddl := range []string{frameworkDDL, versionDDL} {
			if err := createMissing(conn, frameworkTables[i], ddl); err != nil {
				return err
			}
		}
		for _, t := range tables {
			q, err := sql.Create(t)
			if err != nil {
				return err
			}
			text, err := render(q)
			if err != nil {
				return err
			}
			if err := createMissing(conn, t.Name, text); err != nil {
				return err
			}
		}
		_, err := conn.Exec(background, idempotencyExpiryDDL)
		return err
	}()
	_, unlockErr := conn.Exec(background, schemaUnlock)
	if created != nil {
		return created
	}
	return unlockErr
}

// Connect opens a pool of up to size connections to url and creates the tables that do not
// exist, with the generated Create of each of storage.Tables() and the framework's tables. url
// is a connection string pgx reads, with the PG* environment variables as its defaults.
func Connect[Principal, Snapshot, Command, WriteSet, Reply, Error any](
	storage leangage.Storage[Principal, Snapshot, Command, WriteSet, Reply, Error],
	url string, size int, config Config,
) (*Engine[Principal, Snapshot, Command, WriteSet, Reply, Error], error) {
	if size < 1 {
		return nil, fmt.Errorf("%w: size must be at least 1", leangage.ErrBroken)
	}
	parameters, err := config.parameters()
	if err != nil {
		return nil, err
	}
	tables := storage.Tables()
	if !valid(tables) {
		return nil, fmt.Errorf("%w: the tables are not valid", leangage.ErrBroken)
	}
	poolConfig, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, database(err)
	}
	poolConfig.MaxConns = int32(size)
	conn, err := pgx.ConnectConfig(background, poolConfig.ConnConfig.Copy())
	if err != nil {
		return nil, database(err)
	}
	created := create(conn, tables)
	_ = conn.Close(background)
	if created != nil {
		return nil, database(created)
	}
	if len(parameters) != 0 {
		poolConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			for _, p := range parameters {
				if _, err := conn.Exec(ctx, setParameter, p[0], p[1]); err != nil {
					return err
				}
			}
			return nil
		}
	}
	pool, err := pgxpool.NewWithConfig(background, poolConfig)
	if err != nil {
		return nil, database(err)
	}
	return &Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]{
		storage: storage,
		pool:    pool,
		tables:  tables,
		config:  config,
		cache: &cache[Snapshot]{
			capacity: config.CacheTenants,
			tenants:  map[uint64]*remembered[Snapshot]{},
		},
	}, nil
}

// Ready is whether the database answers within 2 seconds on a connection of the pool.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Ready() bool {
	ctx, cancel := context.WithTimeout(background, readyWithin)
	defer cancel()
	c, err := e.pool.Acquire(ctx)
	if err != nil {
		return false
	}
	_, err = c.Exec(ctx, ping)
	release(c, err == nil)
	return err == nil
}

// ExpireReplies deletes up to 1000 stored replies older than [Config.IdempotencyTTL], the oldest
// first, and returns how many. Keyed requests call it once a minute; a job may call it until it
// returns 0.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) ExpireReplies() (int64, error) {
	ttl := e.config.ttlSeconds()
	if ttl == nil {
		return 0, nil
	}
	c, err := e.pool.Acquire(background)
	if err != nil {
		return 0, database(err)
	}
	deleted, err := c.Exec(background, expireReplies, *ttl)
	release(c, err == nil)
	if err != nil {
		return 0, database(err)
	}
	return deleted.RowsAffected(), nil
}

// expireWhenDue deletes a batch of expired replies when [expireEvery] has passed since the last
// one, or at once when that one was full.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) expireWhenDue() {
	e.expireMu.Lock()
	now := time.Now()
	due := e.config.IdempotencyTTL != 0 && !now.Before(e.expireAt)
	if due {
		e.expireAt = now.Add(expireEvery)
	}
	e.expireMu.Unlock()
	if !due {
		return
	}
	if deleted, err := e.ExpireReplies(); err == nil && deleted >= expireBatch {
		e.expireMu.Lock()
		e.expireAt = time.Now()
		e.expireMu.Unlock()
	}
}

// Close closes the pool's connections and releases the snapshots the engine remembers.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Close() {
	e.pool.Close()
	e.release(e.cache.drain()...)
}

// Cached is the number of tenants whose snapshot the engine remembers.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Cached() int {
	e.cache.mu.Lock()
	defer e.cache.mu.Unlock()
	return len(e.cache.tenants)
}

// release releases the snapshots, each in its region.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) release(
	rs ...*remembered[Snapshot],
) {
	for _, r := range rs {
		e.storage.Scoped(r.region, func(k leangage.Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]) {
			k.Release(r.snap)
		})
	}
}

// remember gives the cache the tenant's snapshot and releases what it does not hold.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) remember(
	tenant uint64, r *remembered[Snapshot],
) {
	e.release(e.cache.put(tenant, r)...)
}

func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Stats() Stats {
	return Stats{
		Attempts: e.stats.attempts.Load(),
		Retries:  e.stats.retries.Load(),
		Commits:  e.stats.commits.Load(),
		Replays:  e.stats.replays.Load(),
		Reads:    e.stats.reads.Load(),
		Loads:    e.stats.loads.Load(),
	}
}

// Idle is the number of connections open and idle in the pool.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Idle() int {
	return int(e.pool.Stat().IdleConns())
}

func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) fireLocked(
	c *pgxpool.Conn, tenant uint64,
) *failure {
	if e.config.Hook == nil {
		return nil
	}
	var pid int32
	if err := c.QueryRow(background, backendPid).Scan(&pid); err != nil {
		return lost(c, err)
	}
	e.config.Hook(Attempt{Point: Locked, Tenant: tenant, Pid: pid})
	return nil
}

func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) fire(
	c *pgxpool.Conn, point Point, tenant uint64,
) *failure {
	if e.config.Hook == nil {
		return nil
	}
	var pid int32
	var info TxInfo
	var readOnly, deferrable string
	err := c.QueryRow(background, txInfo).Scan(&pid, &info.Isolation, &readOnly, &deferrable, &info.Vxid)
	if err != nil {
		return lost(c, err)
	}
	info.ReadOnly = readOnly == "on"
	info.Deferrable = deferrable == "on"
	e.config.Hook(Attempt{Point: point, Tenant: tenant, Pid: pid, Tx: &info})
	return nil
}

// prepared is the statement text prepared on c, and its values as parameters.
func prepared(c *pgxpool.Conn, text string, vals []sql.Val) ([]any, error) {
	sd, err := c.Conn().Prepare(background, text, text)
	if err != nil {
		return nil, err
	}
	return arguments(c.Conn().TypeMap(), sd.ParamOIDs, vals)
}

// load is the rows of every table for the tenant, by the generated Select.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) load(
	c *pgxpool.Conn, tv int64,
) ([][][]sql.Val, *failure) {
	all := make([][][]sql.Val, 0, len(e.tables))
	for t := range e.tables {
		selected, err := sql.Select(e.tables, tv, big.NewInt(int64(t)), nil)
		if err != nil || selected == nil {
			return nil, broken("a table has no SELECT")
		}
		text, err := render(selected.Fst)
		if err != nil {
			return nil, broken("a SELECT does not render")
		}
		args, err := prepared(c, text, selected.Snd)
		if err != nil {
			return nil, lost(c, err)
		}
		rows, err := c.Query(background, text, args...)
		if err != nil {
			return nil, lost(c, err)
		}
		table := [][]sql.Val{}
		for rows.Next() {
			row, err := rows.Values()
			if err != nil {
				rows.Close()
				return nil, lost(c, err)
			}
			vals, f := values(c.Conn().TypeMap(), rows.FieldDescriptions(), row)
			if f != nil {
				rows.Close()
				return nil, f
			}
			table = append(table, vals)
		}
		if err := rows.Err(); err != nil {
			return nil, lost(c, err)
		}
		all = append(all, table)
	}
	return all, nil
}

// prepare takes a cached snapshot or reads the tenant's rows. The caller owns
// the snapshot only on success and must remember or release it.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) prepare(
	c *pgxpool.Conn, tenant uint64, tv int64, actor Principal, cmd Command,
) (*remembered[Snapshot], decision[Reply, Error], *failure) {
	var d decision[Reply, Error]
	var version int64
	err := c.QueryRow(background, versionQuery, tv).Scan(&version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, d, lost(c, err)
	}
	r, forgot := e.cache.take(tenant, version)
	if forgot != nil {
		e.release(forgot)
	}
	handedOff := false
	defer func() {
		if r != nil && !handedOff {
			e.release(r)
		}
	}()
	var rows [][][]sql.Val
	if r == nil {
		e.stats.loads.Add(1)
		var f *failure
		rows, f = e.load(c, tv)
		if f != nil {
			return nil, d, f
		}
	}
	if f := e.fire(c, Loaded, tenant); f != nil {
		return nil, d, f
	}
	var ws WriteSet
	fused := false
	if r == nil {
		region := leanfran.NewRegion()
		var snap Snapshot
		var ok bool
		if service, supports := e.storage.(leangage.LoadTransition[Principal, Snapshot, Command, WriteSet, Reply, Error]); supports {
			snap, ws, d.reply, d.refusal, ok = service.LoadTransition(region, actor, rows, cmd)
			fused = true
		} else {
			e.storage.Scoped(region, func(k leangage.Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]) {
				if s, isStorage := k.(leangage.Storage[Principal, Snapshot, Command, WriteSet, Reply, Error]); isStorage {
					snap, ok = s.Load(rows)
				} else {
					snap, ok = e.storage.Load(rows)
				}
			})
		}
		if !ok {
			return nil, d, broken("the stored rows do not load")
		}
		r = &remembered[Snapshot]{version: version, region: region, snap: snap}
	}
	if !fused {
		e.storage.Scoped(r.region, func(k leangage.Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]) {
			ws, d.reply, d.refusal = k.Transition(actor, r.snap, cmd)
		})
	}
	if d.refusal == nil {
		statements, f := e.apply(tv, r, ws)
		if f != nil {
			return nil, d, f
		}
		d.statements = statements
	}
	handedOff = true
	return r, d, nil
}

func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) apply(
	tv int64, r *remembered[Snapshot], ws WriteSet,
) ([]statement, *failure) {
	var statements []statement
	var writes []sql.Write
	applied := false
	defer func() {
		if !applied {
			if closer, ok := any(ws).(interface{ Close() }); ok {
				closer.Close()
			}
		}
	}()
	e.storage.Scoped(r.region, func(k leangage.Kernel[Principal, Snapshot, Command, WriteSet, Reply, Error]) {
		if s, isStorage := k.(leangage.Storage[Principal, Snapshot, Command, WriteSet, Reply, Error]); isStorage {
			writes = s.Writes(ws)
		} else {
			writes = e.storage.Writes(ws)
		}
		r.snap = k.Apply(r.snap, ws)
		applied = true
	})
	for _, write := range writes {
		stmt, err := sql.Plan(write)
		if err != nil {
			return nil, broken("a write does not compile")
		}
		compiled, err := sql.Compile(e.tables, tv, stmt)
		if err != nil || compiled == nil {
			return nil, broken("a write does not compile")
		}
		text, err := render(compiled.Fst)
		if err != nil {
			return nil, broken("a write does not render")
		}
		statements = append(statements, statement{text, compiled.Snd})
	}
	return statements, nil
}

type outcome[Reply, Error any] struct {
	reply   Reply
	refusal *Error
}

// Execute runs the command. A panic of the kernel or the engine fails the request with
// [leangage.ErrBroken]; the attempt's connection is closed.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) Execute(
	actor Principal, cmd Command, idempotency *leangage.Idempotency,
) (reply Reply, refusal *Error, err error) {
	defer func() {
		if p := recover(); p != nil {
			var zero Reply
			reply, refusal, err = zero, nil, fmt.Errorf("%w: the request failed: %v", leangage.ErrBroken, p)
		}
	}()
	read := idempotency == nil && e.storage.ReadOnly(cmd)
	keyed := idempotency != nil
	if keyed {
		e.expireWhenDue()
	}
	for attempt := range e.config.MaxAttempts {
		e.stats.attempts.Add(1)
		var out outcome[Reply, Error]
		var f *failure
		if read {
			e.stats.reads.Add(1)
			out, f = e.readAttempt(actor, cmd)
		} else {
			out, f = e.writeAttempt(actor, cmd, idempotency)
		}
		if f == nil {
			return out.reply, out.refusal, nil
		}
		if !f.retryable(keyed) {
			var zero Reply
			return zero, nil, f.engineError()
		}
		e.stats.retries.Add(1)
		time.Sleep(backoff(attempt))
	}
	var zero Reply
	return zero, nil, leangage.ErrRetriesExhausted
}

// release returns c to the pool when the attempt ended without a failure and holds no advisory
// lock, and closes it otherwise.
func release(c *pgxpool.Conn, clean bool) {
	if clean {
		c.Release()
		return
	}
	ctx, cancel := context.WithTimeout(background, 5*time.Second)
	defer cancel()
	_ = c.Hijack().Close(ctx)
}

// writeAttempt is one attempt on a connection of its own.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) writeAttempt(
	actor Principal, cmd Command, idempotency *leangage.Idempotency,
) (outcome[Reply, Error], *failure) {
	tenant := e.storage.Tenant(actor)
	tv := int64(tenant)
	c, err := e.pool.Acquire(background)
	if err != nil {
		return outcome[Reply, Error]{}, &failure{failPool, err}
	}
	ended := false
	var f *failure
	defer func() {
		unlocked := true
		if e.config.TenantLock {
			_, err := c.Exec(background, unlockAll)
			unlocked = err == nil
		}
		release(c, ended && f == nil && unlocked)
	}()
	var out outcome[Reply, Error]
	if e.config.TenantLock {
		if _, err := c.Exec(background, tenantLock, tv); err != nil {
			f = lost(c, err)
		}
	}
	if f == nil {
		f = e.fireLocked(c, tenant)
	}
	if f == nil {
		out, f = e.transact(c, actor, cmd, idempotency, tv)
	}
	ended = true
	return out, f
}

func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) transact(
	c *pgxpool.Conn, actor Principal, cmd Command, idempotency *leangage.Idempotency, tv int64,
) (outcome[Reply, Error], *failure) {
	var out outcome[Reply, Error]
	tenant := e.storage.Tenant(actor)
	if _, err := c.Exec(background, beginWrite); err != nil {
		return out, lost(c, err)
	}
	expired := false
	if idempotency != nil {
		var fingerprint, stored []byte
		var live bool
		err := c.QueryRow(background, storedReply, tv, idempotency.Scope, idempotency.Key,
			e.config.ttlSeconds()).Scan(&fingerprint, &stored, &live)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return out, lost(c, err)
		case !live:
			expired = true
		default:
			if !bytes.Equal(fingerprint, idempotency.Fingerprint) {
				if _, err := c.Exec(background, rollback); err != nil {
					return out, lost(c, err)
				}
				return out, &failure{failFinal, leangage.ErrIdempotencyConflict}
			}
			reply, ok := e.storage.DecodeStoredReply(stored)
			if !ok {
				return out, broken("a stored reply does not decode")
			}
			if _, err := c.Exec(background, rollback); err != nil {
				return out, lost(c, err)
			}
			e.stats.replays.Add(1)
			out.reply = reply
			return out, nil
		}
	}
	r, d, f := e.prepare(c, tenant, tv, actor, cmd)
	if f != nil {
		return out, f
	}
	kept := false
	defer func() {
		if !kept {
			e.release(r)
		}
	}()
	if d.refusal != nil {
		kept = true
		e.remember(tenant, r)
		if _, err := c.Exec(background, rollback); err != nil {
			return out, lost(c, err)
		}
		out.refusal = d.refusal
		return out, nil
	}
	for _, s := range d.statements {
		args, err := prepared(c, s.text, s.params)
		if err != nil {
			return out, lost(c, err)
		}
		if _, err := c.Exec(background, s.text, args...); err != nil {
			return out, lost(c, err)
		}
	}
	if len(d.statements) != 0 {
		if err := c.QueryRow(background, advance, tv).Scan(&r.version); err != nil {
			return out, lost(c, err)
		}
	}
	if idempotency != nil {
		if expired {
			_, err := c.Exec(background, forgetReply, tv, idempotency.Scope, idempotency.Key)
			if err != nil {
				return out, lost(c, err)
			}
		}
		stored := nonNil(e.storage.EncodeStoredReply(d.reply))
		_, err := c.Exec(background, storeReply, tv, idempotency.Scope, idempotency.Key,
			nonNil(idempotency.Fingerprint), stored)
		if err != nil {
			return out, lost(c, err)
		}
	}
	if f := e.fire(c, Written, tenant); f != nil {
		return out, f
	}
	tag, err := c.Exec(background, commit)
	if err != nil {
		return out, commitFailure(err)
	}
	if tag.String() != commit {
		return out, &failure{failPostgres, fmt.Errorf("COMMIT answered %s", tag)}
	}
	kept = true
	e.remember(tenant, r)
	e.stats.commits.Add(1)
	out.reply = d.reply
	return out, nil
}

// readAttempt is one attempt on the read-only path, on a connection of its own.
func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) readAttempt(
	actor Principal, cmd Command,
) (outcome[Reply, Error], *failure) {
	tenant := e.storage.Tenant(actor)
	tv := int64(tenant)
	c, err := e.pool.Acquire(background)
	if err != nil {
		return outcome[Reply, Error]{}, &failure{failPool, err}
	}
	ended := false
	var f *failure
	defer func() { release(c, ended && f == nil) }()
	var out outcome[Reply, Error]
	out, f = e.readTransact(c, actor, cmd, tenant, tv)
	ended = true
	return out, f
}

func (e *Engine[Principal, Snapshot, Command, WriteSet, Reply, Error]) readTransact(
	c *pgxpool.Conn, actor Principal, cmd Command, tenant uint64, tv int64,
) (outcome[Reply, Error], *failure) {
	var out outcome[Reply, Error]
	if _, err := c.Exec(background, beginRead); err != nil {
		return out, lost(c, err)
	}
	r, d, f := e.prepare(c, tenant, tv, actor, cmd)
	if f != nil {
		return out, f
	}
	kept := false
	defer func() {
		if !kept {
			e.release(r)
		}
	}()
	if d.refusal != nil {
		kept = true
		e.remember(tenant, r)
		if _, err := c.Exec(background, rollback); err != nil {
			return out, lost(c, err)
		}
		out.refusal = d.refusal
		return out, nil
	}
	if len(d.statements) != 0 {
		if _, err := c.Exec(background, rollback); err != nil {
			return out, lost(c, err)
		}
		return out, broken("a read-only command wrote")
	}
	kept = true
	e.remember(tenant, r)
	tag, err := c.Exec(background, commit)
	if err != nil {
		return out, lost(c, err)
	}
	if tag.String() != commit {
		return out, &failure{failPostgres, fmt.Errorf("COMMIT answered %s", tag)}
	}
	e.stats.commits.Add(1)
	out.reply = d.reply
	return out, nil
}

func role(name string) error {
	ok := len(name) > 0 && len(name) <= 63 && (name[0] == '_' || 'a' <= name[0] && name[0] <= 'z')
	for i := 1; ok && i < len(name); i++ {
		b := name[i]
		ok = b == '_' || 'a' <= b && b <= 'z' || '0' <= b && b <= '9'
	}
	if !ok {
		return fmt.Errorf("%w: the role name %q is not [a-z_][a-z0-9_]*", leangage.ErrBroken, name)
	}
	return nil
}

// listed is the first column of the rows of a query, separated by commas.
func listed(admin *pgx.Conn, text string, args ...any) (string, error) {
	rows, err := admin.Query(background, text, args...)
	if err != nil {
		return "", err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return strings.Join(names, ", "), err
}

// Lockdown is run by an administrator of the database: it creates the tables and the
// framework's tables, makes owner own them, and lets engineRole read and write their rows and
// nothing else: it cannot alter, drop or truncate them, nor create anything in their schema. owner
// is created without the right to log in if it does not exist. engineRole must exist; it is refused
// when it is or can become (by membership in other roles) a superuser, a role that creates roles
// or reaches the server's files, or owner. PUBLIC loses CREATE on the schema, and Lockdown fails
// when a role engineRole can become keeps more than it should. It can run again, also on the tables
// of an earlier release.
func Lockdown(tables []sql.Tab, adminURL, owner, engineRole string) error {
	if err := role(owner); err != nil {
		return err
	}
	if err := role(engineRole); err != nil {
		return err
	}
	if owner == engineRole {
		return fmt.Errorf("%w: the owner and the engine's role must differ", leangage.ErrBroken)
	}
	if !valid(tables) {
		return fmt.Errorf("%w: the tables are not valid", leangage.ErrBroken)
	}
	admin, err := pgx.Connect(background, adminURL)
	if err != nil {
		return database(err)
	}
	defer func() { _ = admin.Close(background) }()
	var super bool
	err = admin.QueryRow(background, "SELECT rolsuper FROM pg_roles WHERE rolname = $1", engineRole).Scan(&super)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: the role %s does not exist", leangage.ErrBroken, engineRole)
	case err != nil:
		return database(err)
	case super:
		return fmt.Errorf("%w: the role %s is a superuser", leangage.ErrBroken, engineRole)
	}
	powers, err := listed(admin, rolePowers, engineRole, owner)
	if err != nil {
		return database(err)
	}
	if powers != "" {
		return fmt.Errorf("%w: the role %s has the powers of %s, which can change the tables",
			leangage.ErrBroken, engineRole, powers)
	}
	_, err = admin.Exec(background, fmt.Sprintf(
		"DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') "+
			"THEN CREATE ROLE \"%s\" NOLOGIN; END IF; END $$", owner, owner))
	if err != nil {
		return database(err)
	}
	var login bool
	err = admin.QueryRow(background, "SELECT rolcanlogin FROM pg_roles WHERE rolname = $1", owner).Scan(&login)
	if err != nil {
		return database(err)
	}
	if login {
		return fmt.Errorf("%w: the role %s can log in", leangage.ErrBroken, owner)
	}
	if err := create(admin, tables); err != nil {
		return database(err)
	}
	names := append([]string{}, frameworkTables...)
	for _, t := range tables {
		names = append(names, t.Name)
	}
	var quoted []string
	for _, name := range names {
		q, err := sql.Quote(name)
		if err != nil {
			return fmt.Errorf("%w: the table name %q does not quote", leangage.ErrBroken, name)
		}
		quoted = append(quoted, q)
		_, err = admin.Exec(background, fmt.Sprintf(
			"ALTER TABLE %s OWNER TO \"%s\"; REVOKE ALL ON %s FROM PUBLIC; "+
				"REVOKE ALL ON %s FROM \"%s\"; "+
				"GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO \"%s\"",
			q, owner, q, q, engineRole, q, engineRole))
		if err != nil {
			return database(err)
		}
	}
	_, err = admin.Exec(background, fmt.Sprintf(
		"DO $$ BEGIN "+
			"EXECUTE format('REVOKE CREATE ON SCHEMA %%I FROM PUBLIC, %%I', "+
			"current_schema(), '%s'); "+
			"EXECUTE format('GRANT USAGE ON SCHEMA %%I TO %%I', "+
			"current_schema(), '%s'); END $$", engineRole, engineRole))
	if err != nil {
		return database(err)
	}
	creators, err := listed(admin, schemaCreators, engineRole)
	if err != nil {
		return database(err)
	}
	if creators != "" {
		return fmt.Errorf("%w: the role %s can create in the schema as %s", leangage.ErrBroken, engineRole, creators)
	}
	for _, q := range quoted {
		powers, err := listed(admin, tablePowers, engineRole, q)
		if err != nil {
			return database(err)
		}
		if powers != "" {
			return fmt.Errorf("%w: the role %s can truncate, reference or put triggers on %s as %s",
				leangage.ErrBroken, engineRole, q, powers)
		}
	}
	return nil
}
