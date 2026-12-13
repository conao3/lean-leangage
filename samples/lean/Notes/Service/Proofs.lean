import Notes.Service
import Notes.Store.Proofs
import Notes.Wire.Proofs
import Leangage.Service.Proofs

namespace Notes.Service

open Notes.Kernel Notes.Store Notes.Wire Leangage.Service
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

/-- Exactly the visible notes in ID order, down to the bytes of the JSON. -/
theorem list_response (a : Principal) (h : storage.Stored tv db s) (hl : storage.Loaded tv db rows) :
    let ns := sortKey (·.id) (s.notes.filter fun n =>
      n.shared || n.owner == a.user || (findMember s.members a.user).any (·.admin))
    response (loadRun a rows .listNotes) =
      some ⟨200, (replyValue (.notes ns)).print.toArray⟩ := by
  rw [stored_response h hl, list_notes_spec a s (stored_keyed h)]
  exact congrArg some (response_eq (respond_ok _))

/-- The same visible rows give the same response, including a read refusal. -/
theorem read_response {tv' : Int64} {db' : PgDb} {s' : Snapshot} {rows' : Rows}
    {a : Principal} {c : Command} (hro : readOnly c = true)
    (h : storage.Stored tv db s) (hl : storage.Loaded tv db rows)
    (h' : storage.Stored tv' db' s') (hl' : storage.Loaded tv' db' rows')
    (hv : enc (view a s) = enc (view a s')) :
    response (loadRun a rows c) =
      response (loadRun a rows' c) := by
  obtain ⟨t, t', ht, ht', heq⟩ := stored_noninterference hro h hl h' hl' hv
  simp [response, loadRun, fromRows, ht, ht', run, answer_decide, heq]

end Notes.Service
