import Assay
import Audit.Except
import Calculator.Wire.Proofs

/-!
Breaks the calculator's functions on the wire in small ways and runs the theorems on each broken
version. The build fails when a broken version satisfies every theorem.

The members are the fields of a command, in their order, reversed and rotated, and the same with
a member removed, added, repeated or holding another value. The bodies are the tokens of the
spellings of the commands and lists of tokens close to one. The numbers are few, so that two commands are often the same.
-/

open Plausible Calculator.Kernel Calculator.Wire Leangage Leangage.Json.Lexemes

instance (priority := high) wireArbitraryUInt64 : Arbitrary UInt64 where
  arbitrary := Gen.elements [0, 1, 2, 9, 10, 99, 100, 18446744073709551615] (by decide)

instance (priority := high) wireSampleableUInt64 : SampleableExt UInt64 := SampleableExt.selfContained

def opGen : Gen Op := Gen.elements [.add, .sub, .mul, .div] (by decide)

def commandGen : Gen Command := do
  let n ← (Arbitrary.arbitrary : Gen UInt64)
  match (← Gen.choose Nat 0 2 (Nat.zero_le _)).val with
  | 0 => return .set n
  | 1 => return .apply (← opGen) n
  | _ => return .get

deriving instance Repr for Calculator.Kernel.Principal, Calculator.Kernel.Command

instance (priority := high) wireArbitraryCommand : Arbitrary Command where
  arbitrary := commandGen

instance : Shrinkable Command := ⟨fun _ => []⟩

instance (priority := high) wireSampleableCommand : SampleableExt Command := SampleableExt.selfContained

def otherScalar : Gen Scalar :=
  Gen.elements [.null, .bool true, .number, .num 7, .str "get", .str "pow"] (by decide)

def membersGen : Gen (List (String × Scalar)) := do
  let ms := fields (← commandGen)
  let other ← otherScalar
  let i := (← Gen.choose Nat 0 2 (Nat.zero_le _)).val
  Gen.elements
    [ms, ms, ms.reverse, ms.drop 1 ++ ms.take 1, ms.drop 2 ++ ms.take 2, ms.drop 1, ms.take 1, ms.take 2,
      ms ++ [("x", other)], ("x", other) :: ms, ms ++ ms.take 1, ms.take 1 ++ ms,
      (ms.take i ++ ms.drop (i + 1)), ms.set i (((ms.getD i ("", .null)).1), other),
      ms.set i ("CMD", (ms.getD i ("", .null)).2), []]
    (by simp)

instance (priority := high) wireArbitraryMembers : Arbitrary (List (String × Scalar)) where
  arbitrary := membersGen

instance (priority := high) wireShrinkableMembers : Shrinkable (List (String × Scalar)) :=
  ⟨fun _ => []⟩

instance (priority := high) wireSampleableMembers : SampleableExt (List (String × Scalar)) :=
  SampleableExt.selfContained


def bodyLexemes : Gen (List Lexeme) := do
  let ls := lexemesOf (← commandGen)
  Gen.elements
    [ls, ls, ls, ls.drop 1, ls.dropLast, ls ++ ls, .arrOpen :: ls, [], [.objOpen, .objClose],
      [.objOpen, .key "cmd", .str "get", .key "cmd", .str "get", .objClose],
      [.objOpen, .key "cmd", .str "set", .key "value", .number "6.0", .objClose],
      [.objOpen, .key "value", .number "1", .key "cmd", .str "set", .objClose],
      [.objOpen, .key "cmd", .str "apply", .key "arg", .number "-1", .key "op", .str "add", .objClose],
      [.number "7"]]
    (by simp)

instance (priority := high) wireArbitraryLexemes : Arbitrary (List Lexeme) where
  arbitrary := bodyLexemes

instance (priority := high) wireShrinkableLexemes : Shrinkable (List Lexeme) := ⟨fun _ => []⟩

instance (priority := high) wireSampleableLexemes : SampleableExt (List Lexeme) :=
  SampleableExt.selfContained

instance (priority := high) wireArbitraryString : Arbitrary String where
  arbitrary := do
    let packed := pack (← bodyLexemes)
    let name ← Gen.elements ["add", "sub", "mul", "div", "pow", "", "ad", "Add", "add "] (by decide)
    Gen.elements
      [packed, packed, packed, packed, packed ++ "0", packed ++ "x", packed.dropEnd 1 |>.toString, name, name,
        "{ks}\n3:cmdget", "{ks}\n03:cmdget", "{ksk#}\n3:cmd3:set5:value", "{ksk#}\n3:cmd3:set5:value01",
        "{ksksk#}\n3:cmd5:apply2:op3:pow3:arg1", "{ksk#}\n3:cmd3:set5:value18446744073709551616"]
      (by simp)

instance (priority := high) wireSampleableString : SampleableExt String := SampleableExt.selfContained

instance (priority := high) wireArbitraryBody : Arbitrary Http.Body where
  arbitrary := do
    let packed ← (Arbitrary.arbitrary : Gen String)
    Gen.elements [.json packed, .json packed, .json packed, .notJson, .tooLarge, .unreadable] (by simp)

instance : Shrinkable Http.Body := ⟨fun _ => []⟩

instance (priority := high) wireSampleableBody : SampleableExt Http.Body := SampleableExt.selfContained

deriving instance DecidableEq for Principal, Command, Call

#assay Calculator.Wire.decodeMembers
  using Calculator.Wire.decodeMembers_fields Calculator.Wire.decodeMembers_ok_iff
    Calculator.Wire.decodeMembers_missingCmd_iff Calculator.Wire.decodeMembers_badValue_iff
    Calculator.Wire.decodeMembers_badArg_iff

#assay Calculator.Wire.decodeObject using Calculator.Wire.decodeObject_spec

#assay Calculator.Wire.numbered Calculator.Wire.spelled Calculator.Wire.decode
  using Calculator.Wire.spelled_lexemesOf Calculator.Wire.spelled_iff Calculator.Wire.decode_eq
    Calculator.Wire.decode_encode

#assay Calculator.Wire.opNamed using Calculator.Wire.opNamed_spec

#assay Calculator.Wire.refusalMessage using Calculator.Wire.refusalMessage_spec

private theorem request_result (tenant user exp now : UInt64) (body : Http.Body) :
    request tenant user exp now body =
      if exp < now then .error (Http.refuse 401 "token expired")
      else
        match body with
        | .json packed =>
          match decode packed with
          | .ok cmd => .ok ⟨⟨tenant, user⟩, cmd⟩
          | .error e => .error (Http.refuse 400 (refusalMessage e))
        | .notJson => .error (Http.refuse 400 "body is not JSON")
        | .tooLarge => .error (Http.refuse 413 "request body too large")
        | .unreadable => .error (Http.refuse 400 "request body cannot be read") := by
  split
  · rename_i expired
    exact request_expired expired tenant user body
  · rename_i current
    cases body with
    | json packed => exact request_json current tenant user packed
    | notJson => exact (request_not_json current tenant user).1
    | tooLarge => exact (request_not_json current tenant user).2.1
    | unreadable => exact (request_not_json current tenant user).2.2

#assay Calculator.Wire.request using request_result

#assay Calculator.Wire.answerOf Calculator.Wire.actorOf Calculator.Wire.cmdOf
  using Calculator.Wire.answerOf_refuse Calculator.Wire.call_spec

private theorem respond_ok_fields (reply : Reply) :
    ((respond (.ok reply)).status, (respond (.ok reply)).body.toList) =
      (200, (replyValue reply).print) := by
  obtain ⟨status, body⟩ := respond_ok reply
  rw [status, body]

private theorem respond_error_fields (err : Error) :
    ((respond (.error err)).status, (respond (.error err)).body.toList) =
      (422, (errorValue err).print) := by
  obtain ⟨status, body⟩ := respond_error err
  rw [status, body]

#assay Calculator.Wire.respond using respond_ok_fields respond_error_fields

#assay Calculator.Wire.opFingerprint Calculator.Wire.fingerprint
  using Calculator.Wire.fingerprint_spec Calculator.Wire.fingerprint_injective

#assay Calculator.Wire.scope using Calculator.Wire.scope_spec Calculator.Wire.scope_injective
