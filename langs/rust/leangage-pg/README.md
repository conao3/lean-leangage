# leangage-pg

The PostgreSQL engine (`PgEngine`, `Config`, `lockdown`, and `testing`) that stores tenant
snapshots and idempotent replies for a [`leangage`](https://crates.io/crates/leangage) kernel
using SQL compiled and proved in Lean 4.

```sh
cargo add leangage leangage-pg
```

See the [PostgreSQL overview](https://github.com/conao3/lean-leangage#storing-a-kernel-in-postgresql)
in the repository README and the
[PostgreSQL engine contract](https://github.com/conao3/lean-leangage/blob/master/docs/postgresql.md).
