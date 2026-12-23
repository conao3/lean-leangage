import Leangage.Service
import Leangage.Store

/-!
# Proving a service property once for both engine paths

A storage can represent the same rows by different snapshots. The application
supplies the fact that reloading preserves transition results. This gives equality
of the entire decision, including writes, reply, status and bytes, even on refusal.
-/

namespace Leangage.Service

open Http

variable {A S C W R E : Type}

/-- The status and body to send when the engine succeeds. -/
def answer : Decision W R → Response
  | .error response => response
  | .ok (_, _, response) => response

/-- Project the observable response of a service on rows, preserving load failure. -/
def response (result : Option (S × Decision W R)) : Option Response :=
  (result.map Prod.snd).map answer

theorem response_eq {r : Response} {status : UInt16} {body : List UInt8}
    (spec : r.status = status ∧ r.body.toList = body) :
    r = ⟨status, body.toArray⟩ := by
  rw [← spec.1, ← spec.2, Array.toArray_toList]

theorem decide_spec (transition : A → S → C → Except E (W × R))
    (respond : Except E R → Response) (a : A) (s : S) (c : C) :
    decide transition respond a s c =
      match transition a s c with
      | .error e => .error (respond (.error e))
      | .ok (ws, r) => .ok (ws, r, respond (.ok r)) := by
  unfold decide
  cases transition a s c <;> rfl

theorem answer_decide (transition : A → S → C → Except E (W × R))
    (respond : Except E R → Response) (a : A) (s : S) (c : C) :
    answer (decide transition respond a s c) =
      respond (Except.map Prod.snd (transition a s c)) := by
  cases h : transition a s c <;> simp [decide, h, answer, Except.map]

theorem fromRows_spec (load : Rows → Option S) (run : A → S → C → Decision W R)
    (a : A) (rows : Rows) (c : C) :
    fromRows load run a rows c = (load rows).map (fun s => (s, run a s c)) := by
  cases h : load rows <;> simp [fromRows, h]

variable {k : Kernel} {st : Storage k} {tv : Int64} {db : Sql.PgDb}
  {s : k.Snapshot} {rows : Rows}

/-- The extra property needed beyond preservation of the encoded rows. -/
def ReloadStable (st : Storage k) : Prop :=
  ∀ {tv db s rows}, st.Stored tv db s → st.Loaded tv db rows →
    ∃ t, st.load rows = some t ∧ ∀ a c, k.transition a t c = k.transition a s c

theorem stored_decision (stable : ReloadStable st)
    (respond : Except k.Error k.Reply → Response)
    (h : st.Stored tv db s) (hl : st.Loaded tv db rows) (a : k.Principal) (c : k.Command) :
    (fromRows st.load (decide k.transition respond) a rows c).map Prod.snd =
      some (decide k.transition respond a s c) := by
  obtain ⟨t, ht, heq⟩ := stable h hl
  simp [fromRows, ht, decide, heq a c]

theorem stored_answer (stable : ReloadStable st)
    (respond : Except k.Error k.Reply → Response)
    (h : st.Stored tv db s) (hl : st.Loaded tv db rows) (a : k.Principal) (c : k.Command) :
    response (fromRows st.load (decide k.transition respond) a rows c) =
      some (respond (Except.map Prod.snd (k.transition a s c))) := by
  rw [response, stored_decision stable respond h hl, Option.map_some, answer_decide]

end Leangage.Service
