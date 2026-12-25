# Layout

The libraries that are published live under `langs/`, one directory per language, and the
calculator and the notes under `samples/`, in a package or module per language that refers to
the library of its language by path: `samples/lean` requires `langs/lean`, `samples/rust`
depends on the crates of `langs/rust`, `samples/python` installs `langs/python` in editable
mode, and the `replace` of `samples/go/go.mod` points the module
`github.com/conao3/lean-leangage/langs/go` at `langs/go`.

| Path | Contents |
|---|---|
| [`langs/lean/`](../langs/lean) | the Lake package `leangage`: `Leangage` (the kernel contract, the obligations, the SQL compiler, a model of PostgreSQL, tenant isolation, the storage of a kernel, the token format, the JSON writer, the functions on the tokens of a JSON text, the functions on requests and responses, the authorization guard, the service composition [`Leangage.Service`](../langs/lean/Leangage/Service.lean), and their proofs), `sql-oracle`, `token-oracle` and `json-oracle` (the SQL compiler, the token format and the JSON writer as native programs), `Oracle` (the JSON reader of the request oracles and its RFC 8259 boundary checks `langs/lean/Oracle/JsonTextTest.lean`) |
| [`samples/lean/`](../samples/lean) | the Lake package `leangage-samples`, which requires `langs/lean`: `Calculator` (kernel, table, wire, `Calculator.Service`, and their `Proofs` modules), `Notes` (kernel, policy, tables, wire, `Notes.Service`, and their `Proofs` modules), `calculator-oracle`, `notes-oracle`, `request-oracle` and `notes-request-oracle` (the kernels and the functions on requests as native programs) |
| [`audit/`](../audit) | the leanassay audits, the axiom check and the obligation check, with the files that must fail it (`fail/`) |
| [`tools/`](../tools) | the generators of the test lists, the measurement scripts, `check-doc-refs.py`, and `check-handlers.py`, the check that the request path calls the generated functions and service adapters and that the JSON library is called in the conversion files only |
| [`langs/rust/leangage`](../langs/rust/leangage) | the Rust server library: `Kernel`, `Storage`, `MemoryEngine`, the service adapter `Service` and `Served` (`src/service.rs`), tokens, `POST /rpc` and `GET /readyz` (`http`), the conversion from serde_json to tokens (`json_text`), and the generated SQL compiler, token format, JSON writer, functions on the tokens of a JSON text and functions on requests and responses (`src/gen/`) |
| [`langs/rust/leangage-pg`](../langs/rust/leangage-pg) | the PostgreSQL engine, `lockdown` (the owner and the engine's role), the contract, operations and TLS tests and the test server (`testing`) |
| [`samples/rust/calculator`](../samples/rust/calculator) | the generated kernel, table, wire and service (`src/gen/`, including `calculator_service.rs`), the server, the benchmarks, the HTTP, CLI, differential and PostgreSQL tests |
| [`samples/rust/notes`](../samples/rust/notes) | the generated notes kernel, tables, wire and service (`src/gen/`, including `notes_service.rs`), the server, the HTTP, differential and PostgreSQL tests |
| [`langs/python/`](../langs/python) | the Python server library (`leangage`, with the service adapter `service.py`, the generated `gen/sql.py`, `gen/token_format.py`, `gen/json_format.py`, `gen/json_lexemes.py` and `gen/http_format.py`, the conversion from `json` to tokens `json_text.py`, and `leangage.pg`: the PostgreSQL engine, `lockdown` and the test server `testing`) and its tests (`test/`, among them the PostgreSQL engine's contract tests) |
| [`samples/python/`](../samples/python) | the uv project `leangage-samples`, which uses `langs/python` in place: the calculator (`calculator/leangage_calculator`, with the generated `gen/kernel.py`, `gen/store.py`, `gen/wire.py` and `gen/service.py`, and its tests `calculator/test/`), the notes (`notes/leangage_notes`, with the generated `gen/kernel.py` and `gen/store.py`, and its differential and PostgreSQL tests `notes/test/`) |
| [`langs/go/leangage`](../langs/go/leangage) | the Go server library: `Kernel`, `Storage`, `MemoryEngine`, the service adapter `Domain` and `Service` (`service.go`), tokens, `POST /rpc` and `GET /readyz`, the generated SQL compiler (`gen/sql/`), token format (`gen/token/`), JSON writer (`gen/jsonformat/`), functions on the tokens of a JSON text (`gen/jsonlexemes/`) and functions on requests and responses (`gen/httpformat/`), and the conversion from `encoding/json/jsontext` to tokens (`json_text.go`) |
| [`langs/go/leangage/pg`](../langs/go/leangage/pg) | the PostgreSQL engine, `Lockdown` (the owner and the engine's role), the contract tests and the test server (`pgtest/`) |
| [`samples/go/calculator`](../samples/go/calculator) | the generated kernel (`gen/kernel/`), table (`gen/store/`), wire (`gen/wire/`) and service (`gen/service/`), the calls of the generated service (`service.go`), the server and the benchmarks (`cmd/`), the HTTP, CLI, differential and PostgreSQL tests |
| [`samples/go/notes`](../samples/go/notes) | the generated notes kernel (`gen/kernel/`) and tables (`gen/store/`), the differential, concurrency and PostgreSQL tests |
| [`bench/`](../bench) | servers without a kernel (axum, actix-web, `net/http`, gin, FastAPI, Flask, and axum with tokio-postgres) for the HTTP comparison |
| [`docs/`](.) | the topic guides ([`service.md`](service.md), [`calculator.md`](calculator.md), [`postgresql.md`](postgresql.md), [`notes.md`](notes.md), [`proofs.md`](proofs.md), [`speed.md`](speed.md) and `layout.md`), the measured runs (`speed.json`) and the charts drawn from them |
| [`testdata/`](../testdata) | the command lists (`tools/gen-commands.py`, `tools/gen-notes-commands.py`), the statement list (`tools/gen-statements.py`), the token list (`tools/gen-tokens.py`), the JSON token lists (`tools/gen-json.py`), the request lines (`tools/gen-requests.py`, `tools/gen-notes-requests.py`) and the HTTP transport conformance cases (`testdata/http-cases.txt`) |

## Generation and tests

`make generate` runs `leanfran generate`, which writes the generated Rust, Python and Go from
`langs/lean/` and `samples/lean/` into directories named `gen`, one for each `[[generate]]` table
of [`leanfran.toml`](../leanfran.toml) (see the [service guide](service.md) for how
`Calculator.Service` and `Notes.Service` pair with the wire modules). Git holds those of Go and
ignores those of Rust and Python. The PostgreSQL tests start a server of their own with `initdb`
and `pg_ctl` from the devShell, in a private `0700` temporary directory under `$TMPDIR` (or `/tmp`)
that is removed when the test process exits. `make test-rust`, `make test-python` and
`make test-go` each generate and test one language, the library under `langs/` and then the
samples, and `make test` runs the 3. `make test-python` and `make test-go` build the Rust
calculator server, which the Python and the Go tests run next to their own on a shared database.
The Python packages support Python 3.13 and later: CI runs `make test-python` on the Python 3.14 of
the devShell and, with `UV_PYTHON=3.13`, on 3.13. The systems of the flake are those of
`x86_64-linux`, `aarch64-linux` and `aarch64-darwin` for which the inputs `leanfran` and `leankeel`
have packages.
