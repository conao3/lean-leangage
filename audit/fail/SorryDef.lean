import Audit.Axioms

-- expect: brokenDef depends on the axiom sorryAx

set_option warn.sorry false in
def brokenDef : Nat := sorry

#assert_standard_axioms self
