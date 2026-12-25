# From rows to a response

Suppose a caller can see note 3 and another user owns a private note 9. A fresh
`list_notes` must return note 3 even if PostgreSQL returns note 9 first. Changing the
private note must leave the response alone. These are two different requirements.

| Property | What the Notes service proves |
|---|---|
| `list_response` | Status 200 and the JSON encoding of all shared notes and the caller's own notes, or all notes for an admin, sorted by ID |
| `read_response` | Equal status and body for the same principal and read-only command whenever the two visible views encode the same rows, including refusals |

Run the proofs from this checkout with Nix. The service API is in the source tree.

```sh
nix develop --command lake -d samples/lean build --wfail Notes.Service.Proofs Calculator.Service.Proofs
nix develop --command make generate handlers
```

## Define the functions to generate

After writing a [kernel and policy](notes.md), a [storage mapping](postgresql.md)
and a response encoder, specialize [Leangage.Service](../langs/lean/Leangage/Service.lean).
These are the two definitions in [Notes.Service](../samples/lean/Notes/Service.lean).

```lean
def run (a : Principal) (s : Snapshot) (c : Command) : Decision (List Write) Reply :=
  decide transition Wire.respond a s c

def loadRun (a : Principal) (rows : Rows) (c : Command) :
    Option (Snapshot × Decision (List Write) Reply) :=
  fromRows Store.load run a rows c
```

`Rows` has one list per table in schema order. Each row is a list of SQL values.
`loadRun` returns `none` if the rows fail to load. Otherwise it returns the loaded
snapshot together with the same kind of decision as `run`.

- `.error response` carries a refusal. The engine can cache the loaded snapshot.
- `.ok (writes, reply, response)` gives the engine the write set for `apply` and storage,
  the domain reply for idempotency and the status and bytes for the handler.

## Connect the storage proof

`Storage.stored_load` gives equality of encoded rows. A snapshot can still differ in
list order. An application that returns the first row it sees could answer differently
after a reload. Prove `ReloadStable storage` by showing that the loaded snapshot gives
the same transition for every principal and command. Notes proves this using keyed
rows and sorted listings in [Notes.Store.Proofs](../samples/lean/Notes/Store/Proofs.lean).

Here is a complete use of the [generic theorem](../langs/lean/Leangage/Service/Proofs.lean).
It also works in a separate Lean file importing the sample.

```lean
import Notes

open Leangage.Service Notes.Kernel Notes.Store Notes.Wire

example {tv : Int64} {db : Leangage.Sql.PgDb} {s : Snapshot} {rows : Rows}
    (h : storage.Stored tv db s) (hl : storage.Loaded tv db rows)
    (a : Principal) (c : Command) :
    (Notes.Service.loadRun a rows c).map Prod.snd = some (Notes.Service.run a s c) := by
  have stable : ReloadStable storage := fun hs hr => stored_transition hs hr
  exact stored_decision stable respond h hl a c
```

`Stored` relates the tenant's database to a snapshot through the modeled history.
`Loaded` allows any permutation of each table's selected rows. The equality covers the
whole decision. To prove a property of just the response, use `stored_answer` instead.
It reduces the goal to the status and bytes that `respond` produces for the transition.

In [Notes.Service.Proofs](../samples/lean/Notes/Service/Proofs.lean), `list_response`
uses this reduction, then rewrites the transition with `list_notes_spec` and the response
with `respond_ok`. As an experiment, change the expected status from 200 to 201 in
`list_response` and rerun the first command. Lean rejects the last proof step. Restore
200 to build the sample again.

## Use the generated functions

Add the service module beside the kernel, store and wire modules in
[leanfran.toml](../leanfran.toml). Keep proofs in a separate module imported by the
sample root. The servers use the following adapters for both memory and PostgreSQL.

| Server | Adapter |
|---|---|
| Rust | Implement [Service](../langs/rust/leangage/src/service.rs) with the generated functions and use `Served<K>` for the engine and router. See [Notes](../samples/rust/notes/src/lib.rs). |
| Python | Pass storage, API and the two generated calls to [service](../langs/python/src/leangage/service.py). Use the returned storage and API together as in [Calculator](../samples/python/calculator/leangage_calculator/__init__.py). |
| Go | Implement `Run` and `LoadRun` of [Domain](../langs/go/leangage/service.go) with the generated functions and use `NewService(domain)` for the engine and handler, as in [Calculator](../samples/go/calculator/service.go). Create the loaded snapshot and write set in the region supplied by the engine. |

Memory and a matching PostgreSQL cache entry use `run`. A cache miss uses `loadRun`.
The engine finishes the transaction before the handler sends an accepted response.
A PostgreSQL replay decodes the stored domain reply and calls the generated responder.
Memory reuses the reply and response together. Both skip executing the command again.
Existing kernels can use the separate load and transition
calls through the original storage interface.

The proof starts with a principal and a command and concerns a fresh decision in the
model. Translation, the database, transaction handling, replay and delivery are part
of the [trusted implementation](proofs.md#trusted). The [Notes restart test](../samples/rust/notes/tests/postgres.rs)
checks the visible list through HTTP on a reload and a cache hit, and checks replay
against a reply stored through the original kernel interface.
