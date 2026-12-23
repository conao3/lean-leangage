import Leanassay
import Audit.Except
import Audit.Calculator
import Calculator.Store.Proofs
import Calculator.Service.Proofs

/-!
Breaks the calculator's table and its row functions in small ways and runs the theorems on each
broken version. The build fails when a broken version satisfies every theorem.

Rows are mostly two `BIGINT`s, so that `fromRow` accepts a good share of them, and `load` mostly
receives one table. The instances `#assay` derives for the calculator kernel come from
`Audit.Calculator`.
-/

open Plausible Leangage.Sql

instance storeArbitraryInt64 : Arbitrary Int64 where
  arbitrary := Gen.elements [0, 1, -1, 7, -9223372036854775808, 9223372036854775807] (by decide)

instance storeShrinkableInt64 : Shrinkable Int64 := {}

instance storeArbitraryVal : Arbitrary Val where
  arbitrary := Gen.frequency (pure .null)
    [(8, return .int (← Arbitrary.arbitrary)), (1, pure (.bool true)), (1, pure (.text "a")),
     (1, pure (.bytes #[0])), (1, pure .null)]

instance storeShrinkableVal : Shrinkable Val := {}

instance (priority := high) storeArbitraryRow : Arbitrary (List Val) where
  arbitrary := Gen.frequency (pure [])
    [(6, return [← Arbitrary.arbitrary, ← Arbitrary.arbitrary]), (1, return [← Arbitrary.arbitrary]),
     (1, pure []), (1, return [← Arbitrary.arbitrary, ← Arbitrary.arbitrary, ← Arbitrary.arbitrary])]

instance (priority := high) storeArbitraryTables : Arbitrary (List (List (List Val))) where
  arbitrary := Gen.frequency (pure [])
    [(6, return [← Arbitrary.arbitrary]), (1, pure []),
     (1, return [← Arbitrary.arbitrary, ← Arbitrary.arbitrary])]

#assay Calculator.Store.tables Calculator.Store.toRow Calculator.Store.fromRow
    Calculator.Store.writes Calculator.Store.storeAll Calculator.Store.load
  using Calculator.Store.fromRow_toRow Calculator.Store.toRow_fromRow_run
    Calculator.Store.tables_create Calculator.Store.writes_compile
    Calculator.Store.enc_apply_run Calculator.Store.lookup_storeAll Calculator.Store.load_toRow
    Calculator.Store.load_isSome

-- Give the mutation pass a constant refusal for the otherwise opaque wrapper.
local instance : Inhabited (Leangage.Service.Decision (Option Calculator.Kernel.Memory)
    Calculator.Kernel.Reply) := ⟨.error ⟨0, #[]⟩⟩

#assay Calculator.Service.run using Calculator.Service.run_spec
#assay Calculator.Service.loadRun using Calculator.Service.loadRun_spec

local instance : Arbitrary Leangage.Http.Response where
  arbitrary := return ⟨(← Arbitrary.arbitrary), (← Arbitrary.arbitrary : List UInt8).toArray⟩

local instance : Shrinkable Leangage.Http.Response := {}

-- `Leangage.Service.decide` is polymorphic over distinct `A S C W R E : Type`, so leanassay makes
-- no type-correct broken version of it directly; `Calculator.Service.run` above and
-- `Notes.Service.run` in `Audit/NotesStore.lean` audit its concrete instantiations.
set_option assay.samples 200 in
set_option assay.timeout 60000 in
#assay Leangage.Service.fromRows using Leangage.Service.fromRows_spec
