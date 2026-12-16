import Plausible

/-!
Sampling instances for `Except` values quantified over by the kernel and policy audits.
-/

open Plausible

instance {ε α : Type} [Arbitrary ε] [Arbitrary α] : Arbitrary (Except ε α) where
  arbitrary := do
    if ← Gen.chooseAny Bool then return .ok (← Arbitrary.arbitrary)
    else return .error (← Arbitrary.arbitrary)

instance {ε α : Type} : Shrinkable (Except ε α) := {}
