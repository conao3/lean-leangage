# Speed

Measured on a cloud VM with 4 virtual CPUs (Intel Xeon, 2.10 GHz) and 16 GB of memory by
`tools/measure.py`, which runs every measurement alone and writes the runs to
[`docs/speed.json`](speed.json). `tools/speed-charts.py` draws the charts and prints the
tables from that file. Every number is a rate, so higher is better. All numbers come from one
run of the program. The speed of such a VM changes by up to 2 times between runs, so compare rows
of this file with each other.

### One command through the kernel

Commands per second through `transition` and `apply`. Each cell is the inverse of the median
time of 3 runs; the runs of one cell differ by up to 2 times. M is a million.

![Commands per second by the number of users in the tenant](speed-engine.svg)

| Commands per second | 1 user | 100 users | 1,000 users | 10,000 users |
|---|---:|---:|---:|---:|
| Rust, generated kernel, snapshot as a Rust value | 4.05 M | 57,700 | 5,440 | 564 |
| Rust, generated kernel, snapshot as a Lean value | 4.26 M | 3.85 M | 3.14 M | 2.42 M |
| Rust, memory engine | 3.58 M | 3.14 M | 2.64 M | 2.02 M |
| Rust, a HashMap by hand (not proved) | 26.3 M | 33.3 M | 32.3 M | 32.3 M |
| Go, memory engine | 974,700 | 808,400 | 667,100 | 612,000 |
| Python, memory engine | 32,200 | 25,500 | 23,900 | 21,500 |

### Over HTTP, next to servers without a kernel

Replies per second to `POST /rpc` on the same VM, with `oha` for 8 seconds against a tenant of
one user. Each cell is the mean of 2 runs, and every reply had status 200. The load generator
runs on the same 4 CPUs as the server. Every request carries the same token, so after the
first request the server recognises the header by its bytes and computes no HMAC.

The servers marked "no kernel" ([`bench/`](../bench)) are the usual servers of each language doing
the least a JSON endpoint does: they decode the JSON body and reply with a JSON value. They check
no token, hold no state and call no kernel, so the difference from a leangage row is what the
token check, the engine and the generated kernel cost.

![Replies per second over HTTP, Rust](speed-http-rust.svg)

| Replies per second, Rust | get, 1 connection | apply, 1 connection | get, 64 connections | apply, 64 connections |
|---|---:|---:|---:|---:|
| leangage, Rust (axum) | 20,200 | 19,800 | 143,100 | 133,100 |
| axum, no kernel | 23,400 | 23,300 | 164,600 | 164,900 |
| actix-web, no kernel | 22,100 | 20,800 | 186,900 | 189,900 |

![Replies per second over HTTP, Go](speed-http-go.svg)

| Replies per second, Go | get, 1 connection | apply, 1 connection | get, 64 connections | apply, 64 connections |
|---|---:|---:|---:|---:|
| leangage, Go (net/http) | 10,800 | 10,300 | 62,100 | 58,200 |
| net/http, no kernel | 14,500 | 13,300 | 91,700 | 90,800 |
| gin, no kernel | 14,800 | 13,700 | 77,900 | 70,700 |

![Replies per second over HTTP, Python](speed-http-python.svg)

| Replies per second, Python | get, 1 connection | apply, 1 connection | get, 64 connections | apply, 64 connections |
|---|---:|---:|---:|---:|
| leangage, Python (http.server) | 2,360 | 2,090 | 1,550 | 1,450 |
| FastAPI on uvicorn, 4 processes, no kernel | 3,710 | 3,800 | 15,600 | 16,700 |
| Flask on gunicorn, 4 processes, no kernel | 1,650 | 1,650 | 5,830 | 5,640 |

- The Rust server runs on axum and gives 86% of the replies of axum without a kernel to `get` on
  one connection and 87% on 64, and 85% and 81% to `apply`.
- The Go server runs on `net/http` and gives 74% of the replies of `net/http` without a kernel to
  `get` on one connection and 68% on 64, and 78% and 64% to `apply`.
- The Python server is one process on `http.server`, with one lock around the engine. On one
  connection it gives 64% of the replies of FastAPI to `get` and 55% to `apply`. On 64
  connections it gives fewer than on one, while FastAPI and Flask spread the connections over 4 processes.
- The 2 runs of a cell differ by up to 11% in the Rust table, 16% in the Go table and 18% in the
  Python table.
- Every body is read by the JSON library of the server's language, and every request is decided
  and every reply is made by the generated functions. Reading the body
  `{"cmd":"apply","op":"mul","arg":7}` and deciding the request takes about 0.9 µs in Rust, 1.9 µs
  in Go and 45 µs in Python on the same VM, and about as much with spaces in the body
  (`make bench-bytes`, line (d)): 1.08 million calls per second in Rust, 519,000 in Go and 22,200
  in Python, beside 1.34 million, 423,000 and 175,000 for a decoder written by hand. Timed on their
  own, the library and the conversion file take 0.37 µs, 0.67 µs and 6 µs, and the generated
  `request` 0.35 µs, 1.0 µs and 29 µs. A body crosses into the generated code as one text: a request
  answered before its body is decoded (an expired token) takes about 0.14 µs in Rust, 0.49 µs in
  Go and 12 µs in Python. Line (f) of
  `make bench-bytes` calls the server's `/rpc` handling in process (token check, body, generated
  `request`, engine, `respond`) for the `get` and the `apply` body of the tables above, and so
  shows what a request costs the server apart from the socket: 4.6 µs and 5.2 µs in Rust, 6.8 µs
  and 8.3 µs in Go (48 and 54 allocations), 110 µs and 132 µs in Python.

A generated function that takes a Rust, Python or Go value converts it to Lean's representation on
every call, and its result back. The engines therefore keep each tenant's snapshot as a Lean
value with one owner (`leanfran::Owned<Snapshot>`, `leanfran.Local`, `leanfran.Value[Snapshot]`)
and convert only the principal, the command and the reply; `apply` receives the only reference
to the snapshot and Lean updates it in place.

The Rust memory engine keeps the snapshots under one lock and runs each command on the thread
that calls it: an `Owned` moves between threads with its lock, and lends the snapshot to one
command at a time. A test (`samples/rust/calculator/tests/in_place.rs`) sends commands from several
threads, some of them refused, and checks that the snapshot is still the kind of Lean object
that is updated in place.

The row written by hand keeps the numbers in a `HashMap` and has no proof. It runs 7 times as
many commands as the Rust memory engine for one user, 11 times for 100, 12 times for 1,000 and 16
times for 10,000. The difference is the allocation of the small Lean objects of each call and the
walk down the trie.

The row with the snapshot as a Rust value converts the whole trie on every call, so it falls with
the number of users; the engines don't use it.

The Go memory engine gives each tenant a lock and a `leanfran.Region` of its own, and holds the
tenant's snapshot in a `leanfran.Value` of that region: the commands of one tenant run one at a
time and those of different tenants in parallel, and a lock held only to look a tenant up guards
the table of tenants. The kernel's calls for a command run in `region.WithValues` through
`kernel.Handle.In(scope)`, and `apply` receives the snapshot with `Take()`. A test
(`samples/go/calculator/in_place_test.go`) sends commands from several goroutines, some of them
refused, and checks that the snapshot still has one reference (`IsExclusive`). Another
(`samples/go/calculator/concurrent_test.go`, and the same for the notes) runs the shared command
list on 24 tenants at once (16 for the notes) and checks every reply against Lean's, then closes the
engine and checks with `leanfran.TrackLeakedValues` that no value was dropped while it held a
Lean reference.

### Stored in PostgreSQL

The Rust PostgreSQL engine, on a PostgreSQL server that `tools/measure.py` starts on the same VM
with its default settings, on a Unix socket, after the other measurements and only for these;
its version, the settings that decide the cost of a commit (`fsync`, `synchronous_commit`) and
the file system of its data directory are in `versions` of [`docs/speed.json`](speed.json).
Every commit that writes waits for PostgreSQL to flush its log.

Commands per second through the engine's `execute`, one command at a time on one connection, by
the benchmark of [`samples/rust/calculator`](../samples/rust/calculator) with
`LEANGAGE_DATABASE_URL`. Every command runs in one `SERIALIZABLE` transaction. The engine remembers
the tenant's snapshot with its version, reads the version row, and reads the rows of the tenant only
when another writer moved the version, so the rate doesn't fall with the number of users. Each cell
is the inverse of the median time of 3 runs, each on a new database. The memory engine's row is the
one of the table above.

![Commands per second through the PostgreSQL engine](speed-postgres.svg)

| Commands per second, PostgreSQL | 1 user | 100 users | 1,000 users | 10,000 users |
|---|---:|---:|---:|---:|
| Rust, PostgreSQL engine | 1,120 | 1,150 | 1,100 | 1,190 |
| Rust, memory engine | 3.58 M | 3.14 M | 2.64 M | 2.02 M |

Replies per second to `POST /rpc`, as above, from the Rust calculator server with
`LEANGAGE_DATABASE_URL` and from a server without a kernel on axum and tokio-postgres
([`bench/rust/src/bin/axum_postgres.rs`](../bench/rust/src/bin/axum_postgres.rs)), each with a pool
of 16 connections and a database of its own. The server without a kernel does the least the same
replies take on the same table: `get` reads the user's row with one `SELECT` in a
`SERIALIZABLE READ ONLY DEFERRABLE` transaction, and `apply` writes it with one upsert in a
`SERIALIZABLE` transaction, retried after a serialization failure until it commits. It checks no
token and takes no advisory lock. The leangage server checks the token, reads the rows of the
tenant, runs the kernel and sends the generated statements, and takes the tenant's advisory lock
around each write, so its writes to one tenant wait for each other instead of failing and
retrying.

![Replies per second over HTTP, stored in PostgreSQL](speed-http-postgres.svg)

| Replies per second, PostgreSQL | get, 1 connection | apply, 1 connection | get, 64 connections | apply, 64 connections |
|---|---:|---:|---:|---:|
| leangage, Rust (axum), PostgreSQL engine | 3,310 | 755 | 20,500 | 870 |
| axum and tokio-postgres, no kernel | 3,400 | 1,870 | 21,600 | 1,690 |

- The leangage server gives 97% of the replies of the server without a kernel to `get` on one
  connection and 95% on 64, and 40% and 51% to `apply`. The 2 runs of a cell differ by up to
  8%. An `apply` of the leangage server takes
  the advisory lock, reads and moves the version row and stores the row; the server without a
  kernel sends one upsert.
- A commit that writes waits for the log to reach the disk, so `apply` gives 750 to 1,900
  replies per second on either server, on one connection and on 64: all the requests write to
  one tenant.
