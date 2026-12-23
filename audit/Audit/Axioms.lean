import Lean
import Leangage
import Calculator
import Notes

/-!
Fails the build when a theorem, definition, opaque constant, or axiom of the listed modules depends
on an axiom other than `propext`, `Classical.choice` and `Quot.sound`.
-/

open Lean Elab Command

elab "#assert_standard_axioms " mods:ident+ : command => do
  let env ← getEnv
  let allowed := [``propext, ``Classical.choice, ``Quot.sound]
  let mut checked : Nat := 0
  for m in mods do
    let names : Array Name ←
      if m.getId == `self || m.getId == env.mainModule then
        pure (env.constants.map₂.foldl (fun acc name _ => acc.push name) #[])
      else
        let some idx := env.getModuleIdx? m.getId
          | throwErrorAt m "unknown module {m.getId}"
        pure env.header.moduleData[idx.toNat]!.constNames
    for name in names do
      match env.find? name with
      | some (.thmInfo _) | some (.defnInfo _) | some (.opaqueInfo _) | some (.axiomInfo _) =>
        checked := checked + 1
        for ax in ← liftCoreM (collectAxioms name) do
          unless allowed.contains ax do
            throwError "{name} depends on the axiom {ax}"
      | _ => continue
  if checked == 0 then throwError "no declaration found"
  logInfo m!"{checked} declarations depend only on propext, Classical.choice and Quot.sound"

#assert_standard_axioms Leangage.Kernel Leangage.Obligation Leangage.AuthzProofs
  Leangage.Sql.Proofs Leangage.Sql.Sound Leangage.Sql.Isolation Leangage.Store
  Leangage.Token.Proofs Leangage.Json.Proofs Leangage.Json.Lexemes.Proofs Leangage.Http.Proofs
  Leangage.Service.Proofs
  Calculator.Proofs Calculator.Store.Proofs Calculator.Wire.Proofs Calculator.Service.Proofs
  Notes.Proofs Notes.Store.Proofs Notes.Wire.Proofs Notes.Service.Proofs
