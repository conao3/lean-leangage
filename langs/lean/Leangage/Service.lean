import Leangage.Http
import Leangage.Sql

/-!
# A fresh command, from selected rows to response bytes

An engine with a snapshot calls `decide`. On a cache miss it calls `fromRows` and
keeps the loaded snapshot for the usual apply/commit protocol. A refusal carries
no writes. On acceptance the engine needs the original reply for idempotency.
The response may be sent only after the transaction succeeds.
-/

namespace Leangage.Service

open Http

abbrev Rows := List (List (List Sql.Val))
abbrev Decision (W R : Type) := Except Response (W × R × Response)

variable {A S C W R E : Type}

def decide (transition : A → S → C → Except E (W × R)) (respond : Except E R → Response)
    (actor : A) (snap : S) (cmd : C) : Decision W R :=
  match transition actor snap cmd with
  | .error e => .error (respond (.error e))
  | .ok (ws, reply) => .ok (ws, reply, respond (.ok reply))

/-- A failed load is distinct from a command refused on a valid snapshot. -/
def fromRows (load : Rows → Option S) (run : A → S → C → Decision W R)
    (actor : A) (rows : Rows) (cmd : C) : Option (S × Decision W R) :=
  match load rows with
  | none => none
  | some snap => some (snap, run actor snap cmd)

end Leangage.Service
