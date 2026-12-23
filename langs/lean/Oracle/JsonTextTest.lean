import Oracle.JsonText

/-!
# RFC 8259 boundary checks for `Oracle.JsonText`

Exercises surrogate pairs, lone surrogates, escapes, control bytes, `-0`, leading zeros, 20-digit
and 21-digit integers, floats, exponents, and UTF-8 multibyte boundaries at compile time.
-/

namespace Oracle.JsonTextTest

open Leangage.Json.Lexemes (Lexeme)
open Oracle.JsonText (lexemes)

def parseStr (s : String) : Option (List Lexeme) :=
  lexemes s.toUTF8.toList

-- Valid primitives, objects, and arrays
#guard parseStr "null" == some [.null]
#guard parseStr "true" == some [.bool true]
#guard parseStr "false" == some [.bool false]
#guard parseStr "{\"a\":0,\"b\":[true,null]}" ==
  some [.objOpen, .key "a", .number "0", .key "b", .arrOpen, .bool true, .null, .arrClose, .objClose]

-- Numbers: 0, -0, leading zeros, 20-digit UInt64 max, 20-digit overflow, 21-digit integer, floats
#guard parseStr "0" == some [.number "0"]
#guard parseStr "-0" == some [.number "-"]
#guard parseStr "-1" == some [.number "-"]
#guard parseStr "01" == none
#guard parseStr "-01" == none
#guard parseStr "00" == none
#guard parseStr "18446744073709551615" == some [.number "18446744073709551615"]
#guard parseStr "18446744073709551616" == some [.number "-"]
#guard parseStr "100000000000000000000" == some [.number "-"]
#guard parseStr "1.5" == some [.number "-"]
#guard parseStr "0.0" == some [.number "-"]
#guard parseStr "1e10" == some [.number "-"]
#guard parseStr "1E+2" == some [.number "-"]
#guard parseStr "1e-2" == some [.number "-"]
#guard parseStr "-" == none
#guard parseStr "1." == none
#guard parseStr ".5" == none
#guard parseStr "1e" == none
#guard parseStr "1e+" == none

-- Surrogate pairs and escapes
#guard parseStr "\"\\uD83D\\uDE80\"" == some [.str "🚀"]
#guard parseStr "\"\\uD83D\\uDE00\\n\\\"\\\\\\/\\b\\f\\r\\t\"" == some [.str "😀\n\"\\/\x08\x0c\r\t"]
#guard parseStr "\"\\u0041\\u0061\"" == some [.str "Aa"]
#guard parseStr "\"\\uD800\"" == none
#guard parseStr "\"\\uD800x\"" == none
#guard parseStr "\"\\uD800\\u0041\"" == none
#guard parseStr "\"\\uD800\\uD800\"" == none
#guard parseStr "\"\\uDC00\"" == none
#guard parseStr "\"\\x\"" == none
#guard parseStr "\"\\u123\"" == none
#guard parseStr "\"\\u123g\"" == none

-- Control bytes (0x00..0x1F) unescaped inside strings are rejected
#guard lexemes [34, 0, 34] == none
#guard lexemes [34, 31, 34] == none
#guard lexemes [34, 9, 34] == none

-- UTF-8 multibyte boundaries: valid 2/3/4-byte vs invalid UTF-8 sequences
#guard parseStr "\"é日本🦀\"" == some [.str "é日本🦀"]
#guard lexemes [34, 0xFF, 34] == none
#guard lexemes [34, 0xC0, 0x80, 34] == none
#guard lexemes [34, 0xE3, 0x81, 34] == none

-- Framing and trailing bytes
#guard parseStr "" == none
#guard parseStr "   " == none
#guard parseStr "true false" == none
#guard parseStr "[1," == none
#guard parseStr "{\"a\":1" == none

end Oracle.JsonTextTest
