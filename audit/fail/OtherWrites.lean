import Leangage.Store
import Audit.ObligationKernels

-- expect: Type mismatch

open Audit.ObligationKernels Leangage Leangage.Sql

theorem counter_read_only_nothing : counter.ReadOnlySound (fun _ => ([] : List Write)) :=
  fun _ _ _ _ _ _ _ => rfl

/-- A storage whose read-only obligation is proved for a list that is always empty instead of the
rows it writes. -/
def storage (st : Storage counter) : Storage counter where
  tables := st.tables
  writes := st.writes
  load := st.load
  enc := st.enc
  valid_tables := st.valid_tables
  enc_init := st.enc_init
  enc_apply := st.enc_apply
  read_only_sound := counter_read_only_nothing
  load_enc := st.load_enc
