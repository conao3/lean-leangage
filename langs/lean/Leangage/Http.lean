import Leangage.Token
import Leangage.Json
import Leangage.Json.Lexemes

/-!
# Requests and responses

What a server decides about a request apart from the kernel's command: who the bearer token of
the `Authorization` header claims to be, whether the token has expired, whether an
`Idempotency-Key` header is valid, how long a body the server reads, what a body that is not a JSON
text is answered with, whether a server is ready, and the status and the body of each answer that is
not the kernel's. A server calls `authenticate` or
`authenticateHeader` with the header, checks the HMAC tag of the result itself, validates
`Idempotency-Key` with `idempotencyKey`, reads at most `maxBody` bytes of a body unless it is
configured otherwise, and answers a failure of its own with `failed`. A
kernel's `request` starts with `admit`.
-/

namespace Leangage.Http

/-- The status code and the bytes of the body of an answer. -/
structure Response where
  status : UInt16
  body : Array UInt8
deriving DecidableEq, Repr

/-- A single-valued header after transport framing and visible-ASCII classification. -/
inductive Header where
  /-- The header is not present on the request. -/
  | absent
  /-- The header appeared more than once or held bytes outside visible ASCII (`HTAB` or `0x20..0x7E`). -/
  | invalid
  /-- The header appeared once with visible ASCII text. -/
  | value (s : String)
deriving DecidableEq, Repr

/-- The bytes of the longest body a server reads by default: 2 MiB. -/
def maxBody : UInt64 := 2097152

/-- The body of a request as the server read it. -/
inductive Body where
  /-- The tokens of the JSON text of the body, in the order of the document. -/
  | json (packed : String)
  /-- The JSON library refused the bytes. -/
  | notJson
  /-- The body is longer than the server reads. -/
  | tooLarge
  /-- The connection failed while the server read the body. -/
  | unreadable
deriving DecidableEq, Repr

/-- Why the server answers without the kernel's decision. -/
inductive Failure where
  /-- The HMAC tag of the token is not the tag of its payload. -/
  | badSignature
  /-- The idempotency key was used before with another command. -/
  | conflict
  | stopped
  | retriesExhausted
  | database
  | commitUnknown
  | broken
deriving DecidableEq, Repr

/-- What a bearer token claims, the bytes its tag signs and the tag. -/
structure Bearer where
  tenant : UInt64
  user : UInt64
  exp : UInt64
  payload : Array UInt8
  sig : Array UInt8
deriving DecidableEq, Repr

/-- `{"error":"<message>"}` with a status. -/
def refuse (status : UInt16) (message : String) : Response :=
  ⟨status, Json.writeArray [.objOpen, .key "error", .str message, .objClose]⟩

/-- The answer to a request whose HTTP method is not `POST`. -/
def methodNotAllowed : Response :=
  refuse 405 "method not allowed"

/-- The token of `Bearer <token>`. -/
def bearerToken (header : String) : Option String :=
  (header.dropPrefix? "Bearer ").map (·.copy)

/-- The claims of the token in the `Authorization` header, or the answer to a request without
one. The server then checks the tag. -/
def authenticate (header : Option String) : Except Response Bearer :=
  match header with
  | none => .error (refuse 401 "missing authorization header")
  | some h =>
    match bearerToken h with
    | none => .error (refuse 401 "authorization is not a bearer token")
    | some tok =>
      match Token.parseString tok with
      | none => .error (refuse 401 "malformed token")
      | some p => .ok ⟨p.tenant, p.user, p.exp, p.payload, p.sig⟩

/-- `authenticate` over a transport-classified `Authorization` header. -/
def authenticateHeader : Header → Except Response Bearer
  | .absent => authenticate none
  | .invalid => .error (refuse 401 "malformed authorization header")
  | .value h => authenticate (some h)

/-- The bytes of the longest idempotency key. -/
def maxKey : Nat := 255

/-- Validates `Idempotency-Key`: absent means unkeyed; duplicate, unreadable, or empty values and
values longer than `maxKey` bytes are refused with `400`. -/
def idempotencyKey : Header → Except Response (Option String)
  | .absent => .ok none
  | .invalid => .error (refuse 400 "invalid idempotency key")
  | .value k =>
    if k == "" || maxKey < k.utf8ByteSize then .error (refuse 400 "invalid idempotency key")
    else .ok (some k)

/-- The tokens of the body of a request whose token expires at `exp`, at the time `now`. -/
def admit (exp now : UInt64) (body : Body) : Except Response String :=
  if exp < now then .error (refuse 401 "token expired")
  else
    match body with
    | .json packed => .ok packed
    | .notJson => .error (refuse 400 "body is not JSON")
    | .tooLarge => .error (refuse 413 "request body too large")
    | .unreadable => .error (refuse 400 "request body cannot be read")

def failed : Failure → Response
  | .badSignature => refuse 401 "bad token signature"
  | .conflict => refuse 422 "idempotency key reused"
  | .stopped => refuse 503 "engine stopped"
  | .retriesExhausted => refuse 503 "retries exhausted"
  | .database => refuse 503 "database error"
  | .commitUnknown => refuse 500 "commit outcome unknown"
  | .broken => refuse 500 "engine error"

/-- The answer to a readiness probe: whether the engine can take a request now. -/
def readiness (ready : Bool) : Response :=
  if ready then ⟨200, Json.writeArray [.objOpen, .key "ready", .bool true, .objClose]⟩
  else refuse 503 "engine not ready"

end Leangage.Http
