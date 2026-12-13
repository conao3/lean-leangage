import Calculator.Service
import Calculator.Store.Proofs
import Calculator.Wire.Proofs
import Leangage.Service.Proofs

namespace Calculator.Service

open Calculator.Kernel Calculator.Store Calculator.Wire Leangage.Service
open Leangage.Sql (PgDb)

/-- The engine gets exactly the writes and reply of the transition, or only a refusal. -/
theorem run_spec (a : Principal) (s : Snapshot) (c : Command) :
    run a s c = match transition a s c with
      | .ok (ws, r) => .ok (ws, r, respond (.ok r))
      | .error e => .error (respond (.error e)) := by
  unfold run Leangage.Service.decide
  cases transition a s c <;> rfl

theorem loadRun_spec (a : Principal) (rows : Rows) (c : Command) :
    loadRun a rows c = (load rows).map (fun s => (s, run a s c)) :=
  fromRows_spec load run a rows c

theorem stable : ReloadStable storage := fun h hl => stored_transition h hl

variable {tv : Int64} {db : PgDb} {s : Snapshot} {rows : Rows}

theorem stored_response (h : storage.Stored tv db s) (hl : storage.Loaded tv db rows)
    (a : Principal) (c : Command) :
    response (loadRun a rows c) =
      some (respond (Except.map Prod.snd (transition a s c))) :=
  stored_answer stable respond h hl a c

/-- A get after reloading answers with the caller's number in the stored state. -/
theorem get_response (a : Principal) (h : storage.Stored tv db s) (hl : storage.Loaded tv db rows) :
    response (loadRun a rows .get) =
      some ⟨200, (replyValue (.value (memoryOf s.memories a.user))).print.toArray⟩ := by
  rw [stored_response h hl]
  exact congrArg some (response_eq (respond_ok _))

/-- Division by zero is a refusal with a JSON body, even after a reload. -/
theorem division_by_zero_response (a : Principal) (h : storage.Stored tv db s)
    (hl : storage.Loaded tv db rows) :
    response (loadRun a rows (.apply .div 0)) =
      some ⟨422, (errorValue .divByZero).print.toArray⟩ := by
  rw [stored_response h hl]
  have he : transition a s (.apply .div 0) = .error .divByZero := by simp [transition, compute]
  rw [he]
  exact congrArg some (response_eq (respond_error .divByZero))

end Calculator.Service
