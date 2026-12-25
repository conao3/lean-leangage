import Leangage.Http
import Leangage.Token.Proofs
import Leangage.Json.Proofs

/-!
# What the functions on requests and responses guarantee

- `refuse_status`, `refuse_body`: `refuse status message` has that status, and its body is
  `Value.print` of `{"error": message}`.
- `authenticate_missing`, `authenticate_not_bearer` (`authenticate_other`), `authenticate_bearer`: a request without the
  header is answered 401 `missing authorization header`; a header that is not `Bearer ` followed
  by a text is answered 401 `authorization is not a bearer token`; the header `Bearer <t>` is
  answered 401 `malformed token` when `Token.parseString t` refuses `t`, and gives the fields
  `parseString` returns otherwise.
- `authenticate_ok_iff`: `authenticate` accepts exactly the headers `Bearer <t>` whose `t`
  `parseString` accepts. `authenticate_sound`: for an accepted header, the bytes of `t` are
  `Token.join` of the payload and the tag returned, and the payload is `Token.encodePayload` of
  the tenant, the user and the expiry returned. So the bytes a server checks the tag over are
  every byte of the token before its last dot, and they fix the claims.
  `authenticate_issued`: the header of an issued token gives back what was signed.
- `admit_expired`, `admit_json`, `admit_not_json`: a token whose expiry is before `now` is
  answered 401 `token expired`, whatever the body; otherwise the packed tokens of a body
  are passed on, and a body without tokens is answered 400 `body is not JSON`, 413
  `request body too large` or 400 `request body cannot be read`.
- `maxBody_eq`: a server reads at most 2 MiB of a body by default.
- `idempotencyKey_absent`, `idempotencyKey_invalid`, `idempotencyKey_empty`, `idempotencyKey_long`,
  `idempotencyKey_ok`: a request without the header has no key; a key of 1 to 255 bytes is passed on
  unchanged; every other header is answered 400 `invalid idempotency key`. `idempotencyKey_boundary`
  is the two lengths beside the limit.
- `failed_spec`: the status and the message of each failure.
- `readiness_ready`, `readiness_not_ready`: a server that is ready answers 200 `{"ready":true}`, and
  one that is not 503 `engine not ready`.
-/

namespace Leangage.Http

open Leangage.Token (bytesOf)
open Leangage.Json (Value)

/-- `{"error": message}`. -/
def errorValue (message : String) : Value :=
  .obj [(Json.ascii ['e', 'r', 'r', 'o', 'r'], .str (bytesOf message))]

theorem refuse_status (status : UInt16) (message : String) : (refuse status message).status = status :=
  rfl

/-- The body of a refusal is the JSON value `{"error": message}`. -/
theorem refuse_body (status : UInt16) (message : String) :
    (refuse status message).body.toList = (errorValue message).print := by
  apply Json.writeArray_value
  simp only [List.map, Json.StrTok.toTok, errorValue, Value.toks, Json.membersToks]
  congr

theorem bearerToken_some {h t : String} (hb : bearerToken h = some t) : h = "Bearer " ++ t := by
  simp only [bearerToken, Option.map_eq_some_iff] at hb
  obtain ⟨res, hres, rfl⟩ := hb
  exact String.eq_append_of_dropPrefix?_string_eq_some hres

theorem bearerToken_append (t : String) : bearerToken ("Bearer " ++ t) = some t := by
  cases hb : bearerToken ("Bearer " ++ t) with
  | some t' => rw [(String.append_right_inj _).mp (bearerToken_some hb)]
  | none =>
    exfalso
    simp only [bearerToken, Option.map_eq_none_iff] at hb
    rw [String.dropPrefix?_eq_dropPrefix?_toSlice, String.Slice.dropPrefix?_eq_none_iff] at hb
    simp at hb

theorem bearerToken_eq_some_iff {h t : String} : bearerToken h = some t ↔ h = "Bearer " ++ t :=
  ⟨bearerToken_some, fun e => e ▸ bearerToken_append t⟩

theorem bearerToken_none {h : String} (hn : ∀ t, h ≠ "Bearer " ++ t) : bearerToken h = none := by
  cases hb : bearerToken h with
  | none => rfl
  | some t => exact absurd (bearerToken_some hb) (hn t)

/-- A request without the header. -/
theorem authenticate_missing :
    authenticate none = .error (refuse 401 "missing authorization header") :=
  rfl

/-- A header that is not `Bearer ` and a text. -/
theorem authenticate_not_bearer {h : String} (hn : ∀ t, h ≠ "Bearer " ++ t) :
    authenticate (some h) = .error (refuse 401 "authorization is not a bearer token") := by
  simp [authenticate, bearerToken_none hn]

/-- A header that does not start with `Bearer `. -/
theorem authenticate_other (h : String) (hn : h.startsWith "Bearer " = false) :
    authenticate (some h) = .error (refuse 401 "authorization is not a bearer token") := by
  apply authenticate_not_bearer
  intro t e
  subst e
  simp at hn

/-- The header `Bearer <t>` is decided by `Token.parseString t`. -/
theorem authenticate_bearer (t : String) :
    authenticate (some ("Bearer " ++ t)) =
      match Token.parseString t with
      | none => .error (refuse 401 "malformed token")
      | some p => .ok ⟨p.tenant, p.user, p.exp, p.payload, p.sig⟩ := by
  simp only [authenticate, bearerToken_append]
  cases Token.parseString t <;> rfl

/-- `authenticate` accepts exactly the headers `Bearer <t>` whose `t` `parseString` accepts. -/
theorem authenticate_ok_iff {header : Option String} {b : Bearer} :
    authenticate header = .ok b ↔
      ∃ t p, header = some ("Bearer " ++ t) ∧ Token.parseString t = some p ∧
        b = ⟨p.tenant, p.user, p.exp, p.payload, p.sig⟩ := by
  constructor
  · intro h
    cases header with
    | none => cases h
    | some hd =>
      cases hb : bearerToken hd with
      | none => simp [authenticate, hb] at h
      | some t =>
        have he := bearerToken_some hb
        subst he
        rw [authenticate_bearer] at h
        cases hp : Token.parseString t with
        | none => simp [hp] at h
        | some p =>
          simp only [hp, Except.ok.injEq] at h
          exact ⟨t, p, rfl, hp, h.symm⟩
  · rintro ⟨t, p, rfl, hp, rfl⟩
    rw [authenticate_bearer, hp]

/-- What a server checks the tag over: for an accepted header `Bearer <t>`, `t` is `join` of the
payload and the tag returned, and the payload is `encodePayload` of the claims returned. -/
theorem authenticate_sound {header : Option String} {b : Bearer} (h : authenticate header = .ok b) :
    ∃ t, header = some ("Bearer " ++ t) ∧
      bytesOf t = Token.join b.payload.toList b.sig.toList ∧
      b.payload.toList = Token.encodePayload b.tenant b.user b.exp := by
  obtain ⟨t, p, rfl, hp, rfl⟩ := authenticate_ok_iff.mp h
  have hc := Token.parseString_canon hp
  exact ⟨t, rfl, hc.2, hc.1⟩

/-- The header of an issued token gives back what was signed. -/
theorem authenticate_issued {t : String} (tenant user exp : UInt64) (sig : List UInt8)
    (h : bytesOf t = Token.join (Token.encodePayload tenant user exp) sig) :
    authenticate (some ("Bearer " ++ t)) =
      .ok ⟨tenant, user, exp, (Token.encodePayload tenant user exp).toArray, sig.toArray⟩ := by
  rw [authenticate_bearer, Token.parseString_join tenant user exp sig h]

/-- An expired token is refused, whatever the body. -/
theorem admit_expired {exp now : UInt64} (h : exp < now) (body : Body) :
    admit exp now body = .error (refuse 401 "token expired") := by
  simp [admit, h]

/-- The tokens of a body pass with a token that has not expired. -/
theorem admit_json {exp now : UInt64} (h : ¬exp < now) (packed : String) :
    admit exp now (.json packed) = .ok packed := by
  simp [admit, h]

/-- A body without tokens, with a token that has not expired. -/
theorem admit_not_json {exp now : UInt64} (h : ¬exp < now) :
    admit exp now .notJson = .error (refuse 400 "body is not JSON") ∧
      admit exp now .tooLarge = .error (refuse 413 "request body too large") ∧
      admit exp now .unreadable = .error (refuse 400 "request body cannot be read") := by
  simp [admit, h]

/-- The status of a failure. -/
def failureStatus : Failure → UInt16
  | .badSignature => 401
  | .conflict => 422
  | .stopped | .retriesExhausted | .database => 503
  | .commitUnknown | .broken => 500

/-- The message of a failure. -/
def failureMessage : Failure → List Char
  | .badSignature => "bad token signature".toList
  | .conflict => "idempotency key reused".toList
  | .stopped => "engine stopped".toList
  | .retriesExhausted => "retries exhausted".toList
  | .database => "database error".toList
  | .commitUnknown => "commit outcome unknown".toList
  | .broken => "engine error".toList

/-- The status and the body of each failure. -/
theorem failed_spec (f : Failure) :
    (failed f).status = failureStatus f ∧
      (failed f).body.toList =
        (Value.obj [(Json.ascii ['e', 'r', 'r', 'o', 'r'], .str (Json.ascii (failureMessage f)))]).print := by
  cases f <;> exact ⟨rfl, by rw [failed, refuse_body]; rfl⟩

/-- `methodNotAllowed` is `refuse 405 "method not allowed"`. -/
theorem methodNotAllowed_eq : methodNotAllowed = refuse 405 "method not allowed" :=
  rfl

/-- `methodNotAllowed` has status 405 and body `{"error": "method not allowed"}`. -/
theorem methodNotAllowed_spec :
    methodNotAllowed.status = 405 ∧
      methodNotAllowed.body.toList = (errorValue "method not allowed").print :=
  ⟨rfl, by rw [methodNotAllowed, refuse_body]⟩

theorem authenticateHeader_absent :
    authenticateHeader .absent = .error (refuse 401 "missing authorization header") :=
  rfl

theorem authenticateHeader_invalid :
    authenticateHeader .invalid = .error (refuse 401 "malformed authorization header") :=
  rfl

theorem authenticateHeader_value (h : String) :
    authenticateHeader (.value h) = authenticate (some h) :=
  rfl

theorem idempotencyKey_absent : idempotencyKey .absent = .ok none :=
  rfl

theorem idempotencyKey_invalid :
    idempotencyKey .invalid = .error (refuse 400 "invalid idempotency key") :=
  rfl

theorem idempotencyKey_empty :
    idempotencyKey (.value "") = .error (refuse 400 "invalid idempotency key") :=
  rfl

/-- A key of 1 to 255 bytes. -/
theorem idempotencyKey_ok (k : String) (hk : k ≠ "") (hl : k.utf8ByteSize ≤ 255) :
    idempotencyKey (.value k) = .ok (some k) := by
  have hbeq : (k == "") = false := beq_false_of_ne hk
  have hlt : ¬255 < k.utf8ByteSize := Nat.not_lt.2 hl
  simp [idempotencyKey, maxKey, hbeq, hlt]

/-- A key longer than 255 bytes. -/
theorem idempotencyKey_long (k : String) (hl : 255 < k.utf8ByteSize) :
    idempotencyKey (.value k) = .error (refuse 400 "invalid idempotency key") := by
  simp [idempotencyKey, maxKey, hl]

/-- `n` times the letter `a`. -/
def letters (n : Nat) : String :=
  String.ofList (List.replicate n 'a')

/-- `idempotencyKey_long` without a hypothesis: any key that starts with 256 letters. -/
theorem idempotencyKey_extended (k : String) :
    idempotencyKey (.value (letters 256 ++ k)) =
      .error (refuse 400 "invalid idempotency key") := by
  apply idempotencyKey_long
  have h : (letters 256).utf8ByteSize = 256 := by decide +kernel
  rw [String.utf8ByteSize_append, h]
  omega

/-- A key of 255 letters passes, and one of 256 does not. -/
theorem idempotencyKey_boundary :
    idempotencyKey (.value (letters 255)) = .ok (some (letters 255)) ∧
      idempotencyKey (.value (letters 256)) = .error (refuse 400 "invalid idempotency key") :=
  ⟨idempotencyKey_ok _ (by decide +kernel) (by decide +kernel),
    idempotencyKey_long _ (by decide +kernel)⟩

/-- A server reads at most 2 MiB of a body by default. -/
theorem maxBody_eq : maxBody = 2 * 1024 * 1024 :=
  rfl

/-- The answer of a server that is ready is 200 `{"ready":true}`. -/
theorem readiness_ready :
    (readiness true).status = 200 ∧
      (readiness true).body.toList =
        (Value.obj [(Json.ascii ['r', 'e', 'a', 'd', 'y'], .bool true)]).print := by
  refine ⟨rfl, ?_⟩
  apply Json.writeArray_value
  simp only [List.map, Json.StrTok.toTok, Value.toks, Json.membersToks]
  congr

/-- The answer of a server that is not ready is 503 `{"error":"engine not ready"}`. -/
theorem readiness_not_ready : readiness false = refuse 503 "engine not ready" :=
  rfl

end Leangage.Http
