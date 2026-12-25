import Leanassay
import Audit.Except
import Audit.Token
import Leangage.Http.Proofs

/-!
Breaks the functions on requests and responses in small ways and runs the theorems on each broken
version. The build fails when a broken version satisfies every theorem.

The headers are `Bearer ` followed by a token of `Audit.Token`, accepted or nearly accepted, and
headers close to that: another scheme, another case, no space, two spaces, no token. `refuse`
is one constructor applied to its arguments, and leanassay makes no broken version of it.
-/

open Plausible Leangage.Http

def headerText : Gen String := do
  let tok ← tokenText
  Gen.elements
    [s!"Bearer {tok}", s!"Bearer {tok}", s!"Bearer {tok}", s!"bearer {tok}", s!"Basic {tok}", tok,
      s!"Bearer  {tok}", s!" Bearer {tok}", "Bearer", "Bearer ", ""]
    (by simp)

instance (priority := high) httpArbitraryString : Arbitrary String where
  arbitrary := Gen.frequency (pure "") [(3, headerText), (3, tokenText)]

#assay Leangage.Http.bearerToken using Leangage.Http.bearerToken_append

#assay Leangage.Http.authenticate
  using Leangage.Http.authenticate_missing Leangage.Http.authenticate_other
    Leangage.Http.authenticate_bearer

#assay Leangage.Http.authenticateHeader
  using Leangage.Http.authenticateHeader_absent Leangage.Http.authenticateHeader_invalid
    Leangage.Http.authenticateHeader_value

#assay Leangage.Http.maxBody using Leangage.Http.maxBody_eq

#assay Leangage.Http.idempotencyKey Leangage.Http.maxKey
  using Leangage.Http.idempotencyKey_absent Leangage.Http.idempotencyKey_invalid
    Leangage.Http.idempotencyKey_empty Leangage.Http.idempotencyKey_ok
    Leangage.Http.idempotencyKey_extended Leangage.Http.idempotencyKey_boundary

#assay Leangage.Http.readiness
  using Leangage.Http.readiness_ready Leangage.Http.readiness_not_ready

#assay Leangage.Http.methodNotAllowed using Leangage.Http.methodNotAllowed_eq

#assay Leangage.Http.admit
  using Leangage.Http.admit_expired Leangage.Http.admit_json Leangage.Http.admit_not_json

#assay Leangage.Http.failed using Leangage.Http.failed_spec
