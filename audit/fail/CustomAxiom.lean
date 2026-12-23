import Audit.Axioms

-- expect: unprovedAxiom depends on the axiom unprovedAxiom

axiom unprovedAxiom : False

#assert_standard_axioms self
