<p align="center"><img src="docs/assets/banner.png" alt="leangage: web services whose core is one pure function, proved in Lean 4" width="880"></p>
<p align="center"><strong>Web services whose core is one pure function, proved in Lean 4 and generated to Rust, Python and Go</strong></p>
<p align="center"><a href="https://github.com/conao3/lean-leangage/actions/workflows/ci.yml"><img src="https://github.com/conao3/lean-leangage/actions/workflows/ci.yml/badge.svg?branch=master" alt="CI"></a> <a href="LICENSE"><img src="https://img.shields.io/github/license/conao3/lean-leangage" alt="License: Apache-2.0"></a> <a href="langs/lean/lean-toolchain"><img src="https://img.shields.io/badge/Lean-v4.37.1-blue" alt="Lean v4.37.1"></a> <a href="langs/rust/Cargo.toml"><img src="https://img.shields.io/badge/Rust-edition%202024-orange" alt="Rust edition 2024"></a> <a href="langs/python/pyproject.toml"><img src="https://img.shields.io/badge/Python-%E2%89%A53.13-3776AB" alt="Python 3.13 or later"></a> <a href="langs/go/go.mod"><img src="https://img.shields.io/badge/Go-1.27-00ADD8" alt="Go 1.27"></a> <a href="https://github.com/conao3/lean-leangage/stargazers"><img src="https://img.shields.io/github/stars/conao3/lean-leangage?style=flat" alt="GitHub stars"></a></p>
<p align="center"><a href="#quick-start">Quick start</a> | <a href="#key-capabilities">Capabilities</a> | <a href="#proved-and-trusted">Trust model</a> | <a href="#speed">Speed</a> | <a href="#documentation">Docs</a> | <a href="#development">Development</a></p>

# leangage

Hand-written authorization checks and SQL reload code easily drift from their specification: a row-order change or a missed filter in PostgreSQL can leak a private row or drop a visible one. `leangage` lets you define a tenant's state transition, authorization policy, and table schema once in Lean 4, prove the exact HTTP status and JSON bytes returned from reloaded rows, and compile the same kernel to Rust, Python, and Go servers via [leanfran](https://github.com/conao3/lean-leanfran).

## Quick start

Check the Notes service proofs with one command:

```sh
nix develop --command lake -d samples/lean build --wfail Notes.Service.Proofs
```

```text
# Before: changing expected status 200 to 201 in Notes/Service/Proofs.lean fails to build
error: samples/lean/Notes/Service/Proofs.lean:40:8: Application type mismatch: ... expected some { status := 201, ... }

# After: the proved 200 specification builds, and the generated server answers as proved
Build completed successfully.
POST /rpc {"cmd":"list_notes"} -> 200 {"notes":[{"id":3,"owner":1,"shared":true,"body":"visible"}]}
```

Generate and run the Calculator server in Rust, Python, or Go inside `nix develop`:

```console
$ make generate
$ export LEANGAGE_SECRET=dev-secret
$ TOKEN=$(cd samples/rust && LEANGAGE_ISSUE=1:7 cargo run --release -q --bin leangage-calculator)
$ cd samples/rust && LEANGAGE_LISTEN=127.0.0.1:8080 cargo run --release -q --bin leangage-calculator &
$ curl -s -H "Authorization: Bearer $TOKEN" -d '{"cmd":"set","value":6}' 127.0.0.1:8080/rpc
{"value":6}
$ curl -s -H "Authorization: Bearer $TOKEN" -d '{"cmd":"apply","op":"mul","arg":7}' 127.0.0.1:8080/rpc
{"value":42}
$ curl -s -H "Authorization: Bearer $TOKEN" -d '{"cmd":"apply","op":"div","arg":0}' 127.0.0.1:8080/rpc
{"error":"division_by_zero"}
```

The Python (`samples/python`) and Go (`samples/go`) servers run the same generated Lean modules and accept the same bearer token and requests. Set `LEANGAGE_DATABASE_URL` to store snapshots in PostgreSQL across all three servers with 24-hour `Idempotency-Key` replay.

## Key capabilities

- **Pure proved kernels**: A kernel takes `(actor, snapshot, command)` and returns writes and a reply or refusal (`samples/lean/Calculator/Kernel.lean`, `samples/lean/Notes/Kernel.lean`).
- **Generic authorization guard (`Leangage/Authz.lean`)**: Proves `guard_authorized`, `guard_complete`, `guard_viewed_authorized`, and `guard_viewed_noninterference` once for every kernel and policy.
- **Verified SQL compiler (`Leangage.Sql`)**: Compiles tenant-scoped PostgreSQL queries (`$1` tenant key) in `SERIALIZABLE` transactions with `compile_sound` and `tenant_isolation` proved against a PostgreSQL model.
- **Generated HTTP request/response path**: Generated `authenticate`, `idempotencyKey`, `request`, `run`/`loadRun`, `respond`, and `failed` decide every `POST /rpc` status and JSON body; `tools/check-handlers.py` ensures hand-written axum / `http.server` / `net/http` handlers contain no status codes or JSON logic.

## Proved and trusted

| Layer | Scope | Verification |
|---|---|---|
| [Proved](docs/proofs.md#proved) | Calculator & Notes kernels, `Leangage.Service`, `Authz` guard, SQL compiler & tenant isolation, bearer token format, JSON writer, request decoding, HTTP status/body | Lean 4 theorems depending only on `propext`, `Classical.choice`, `Quot.sound` |
| [Checked](docs/proofs.md#checked) | Rust/Python/Go parity with Lean, handler call sites, HTTP conformance, PostgreSQL contracts, theorem strength | `make check` (8,000 differential commands, `check-handlers.py`, PG tests), `make audit` ([leanassay](https://github.com/conao3/lean-leanassay)) |
| [Trusted](docs/proofs.md#trusted) | HTTP transports (axum, `http.server`, `net/http`), JSON tokenizers, HMAC-SHA256/clock, DB drivers & PostgreSQL, `leanfran` & compilers | Covered by integration and differential tests |

## Speed

Measured with `oha` on a 4-vCPU VM (`tools/measure.py`, mean of 2 runs, replies/sec, higher is better). Rust delivers 81% to 87% of raw axum throughput; Go delivers 64% to 78% of raw `net/http`.

![Replies per second over HTTP, Rust](docs/speed-http-rust.svg)

| Replies/sec (Rust) | `get` (1 conn) | `apply` (1 conn) | `get` (64 conn) | `apply` (64 conn) |
|---|---:|---:|---:|---:|
| leangage, Rust (axum) | 20,200 | 19,800 | 143,100 | 133,100 |
| axum, no kernel | 23,400 | 23,300 | 164,600 | 164,900 |

![Replies per second over HTTP, Go](docs/speed-http-go.svg)

| Replies/sec (Go) | `get` (1 conn) | `apply` (1 conn) | `get` (64 conn) | `apply` (64 conn) |
|---|---:|---:|---:|---:|
| leangage, Go (`net/http`) | 10,800 | 10,300 | 62,100 | 58,200 |
| `net/http`, no kernel | 14,500 | 13,300 | 91,700 | 90,800 |

Full benchmarks (kernel-only, Python, PostgreSQL) in [docs/speed.md](docs/speed.md).

## Documentation

- [Service proofs walkthrough](docs/service.md) and [Proved vs. trusted matrix](docs/proofs.md)
- [Calculator guide & server operations](docs/calculator.md) and [Notes authorization example](docs/notes.md)
- [PostgreSQL storage & lockdown](docs/postgresql.md)
- [Repository layout](docs/layout.md) and [Benchmarks](docs/speed.md)

## Development

```sh
nix develop --command make check   # format, proofs, axioms, leankeel, generation, call sites, tests
nix develop --command make audit   # leanassay mutation audit
nix develop --command make test-go # generation and tests for one language (test-rust, test-python, test-go)
nix run                            # run the Rust calculator server
```

Published server libraries: [`leangage`](https://crates.io/crates/leangage) & [`leangage-pg`](https://crates.io/crates/leangage-pg) (crates.io), [`leangage`](https://pypi.org/project/leangage/) (PyPI), and `github.com/conao3/lean-leangage/langs/go` (Go).

## License

[Apache-2.0](LICENSE). Parts of the Lean source are based on [h5i](https://github.com/h5i-dev/h5i); see [`NOTICE`](NOTICE).
