"""Fails unless the request path of the calculator's three servers and of the notes server calls
the generated functions.

For each file of the path it requires the calls of the functions generated from
`langs/lean/Leangage/Http.lean`, `samples/lean/Calculator/Wire.lean` and
`samples/lean/Notes/Wire.lean` and the two Service modules, and refuses a JSON library, a status code written in the file (a
constant of the HTTP library or a number from 100 to 599) and the JSON writer called by hand. A test
passes whichever code a handler runs; this check reads the handlers.

The JSON text of a body is read by the JSON library of each language in one file per language
(`CONVERSIONS`), which hands the tokens to the generated functions. For those files the check
requires the library's reading call and refuses a status code, the JSON writer, a value of the
library that holds members by name, a member looked up by name and a comparison with a text.
"""

import re
import sys
from pathlib import Path

ROOT = Path(__file__).parent.parent

STATUS = (r"\b[1-5][0-9][0-9]\b", "a status code")

RUST = [
    (r"serde", "serde"),
    (r"StatusCode::[A-Z]", "a status constant"),
    (r"json_format", "the JSON writer"),
    STATUS,
]
PYTHON = [
    (r"\bjson\b", "json"),
    (r"HTTPStatus", "a status constant"),
    (r"json_format", "the JSON writer"),
    STATUS,
]
GO = [
    (r"encoding/json", "encoding/json"),
    (r"http\.Status", "a status constant"),
    (r"jsonformat", "the JSON writer"),
    STATUS,
]

LOOKUP = [
    (r"\.get\(", "a member looked up by name"),
    (r"[\w)\]]\[\s*[\"']", "a member looked up by name"),
    (
        r"[!=]=\s*(\"|'[^']{2,}')|(\"|'[^']{2,}')\s*[!=]=",
        "a comparison with a text",
    ),
    (r"json_format|jsonformat", "the JSON writer"),
    STATUS,
]
RUST_TEXT = [
    (r"serde_json::(Value|Map|from_|json!)", "a value of serde_json"),
    (r"\bas_(str|u64|i64|f64|bool|object|array|null)\(", "a value of serde_json"),
    (r"[\"']\s*=>", "a comparison with a text"),
    (r"StatusCode::[A-Z]", "a status constant"),
    *LOOKUP,
]
PYTHON_TEXT = [
    (r"\bdict\b|\.items\(|\.keys\(", "a dict"),
    (r"\bin\s*[(\[{\"']", "a comparison with a text"),
    (r"HTTPStatus", "a status constant"),
    *LOOKUP,
]
GO_TEXT = [
    (r"map\[", "a map"),
    (
        r"json\.(Unmarshal|Valid|RawMessage)|\.Decode\(|json:\"",
        "a value of encoding/json",
    ),
    (r"case\s+\"", "a comparison with a text"),
    (r"http\.Status", "a status constant"),
    *LOOKUP,
]

# The file, what it must call, what it must not hold, and where the checked text ends.
FILES = [
    (
        "langs/rust/leangage/src/http.rs",
        [
            "verifier.admit(", "http_format::authenticate_header(", "http_format::idempotency_key(",
            "A::request(", "A::respond(", "A::fingerprint(", "A::scope(", "http_format::failed(",
            "http_format::readiness(", "http_format::max_body(",
            "json_text::tokens(", "Body::TooLarge", "Body::Unreadable",
        ],
        RUST,
        None,
    ),
    (
        "langs/rust/leangage/src/token.rs",
        ["http_format::authenticate(", "http_format::failed(Failure::BadSignature)"],
        RUST,
        "#[cfg(test)]",
    ),
    (
        "samples/rust/calculator/src/lib.rs",
        [
            "wire::request(", "wire::respond(", "wire::fingerprint(", "wire::scope(",
            "service::local::run(", "service::load_run(",
        ],
        RUST,
        None,
    ),
    (
        "samples/rust/notes/src/lib.rs",
        [
            "wire::request(", "wire::respond(", "wire::fingerprint(", "wire::scope(", "wire::encode_reply(",
            "wire::decode_reply(", "json_text::tokens(",
            "service::local::run(", "service::load_run(",
        ],
        RUST,
        None,
    ),
    (
        "langs/python/src/leangage/http.py",
        [
            "verifier.admit(", "http_format.authenticateHeader(", "http_format.idempotencyKey(",
            "api.request(", "api.respond(", "api.fingerprint(", "api.scope(", "http_format.failed(",
            "http_format.readiness(", "tokens(data)",
        ],
        PYTHON,
        None,
    ),
    (
        "langs/python/src/leangage/token.py",
        ["http_format.authenticate(", "http_format.failed(http_format.Failure.badSignature)"],
        PYTHON,
        None,
    ),
    (
        "samples/python/calculator/leangage_calculator/__init__.py",
        [
            "wire.request.lean(", "wire.answerOf.lean(", "wire.actorOf.lean(", "wire.cmdOf.lean(",
            "respond=wire.respond", "wire.fingerprint.lean(", "wire.scope.lean(",
            "generated.run.local(", "generated.loadRun.lean(",
        ],
        PYTHON,
        None,
    ),
    (
        "langs/go/leangage/http.go",
        [
            "httpformat.MethodNotAllowed(", "verifier.Admit(", "httpformat.AuthenticateHeader(",
            "httpformat.IdempotencyKey(", "api.Request(", "api.Respond(", "api.Fingerprint(",
            "api.Scope(", "httpformat.Failed(", "httpformat.Readiness(",
            "httpformat.MaxBody(", "Tokens(",
        ],
        GO,
        None,
    ),
    (
        "langs/go/leangage/token.go",
        ["httpformat.Authenticate(", "httpformat.Failed(httpformat.FailureBadSignature())"],
        GO,
        None,
    ),
    (
        "samples/go/calculator/calculator.go",
        ["wire.Request(", "wire.Respond(", "wire.Fingerprint(", "wire.Scope("],
        GO,
        None,
    ),
    (
        "samples/go/calculator/service.go",
        ["service.Handle.In(c.scope).Run(", "service.LoadRun("],
        GO,
        None,
    ),
    (
        "langs/go/leangage/service.go",
        ["s.domain.Run(", "s.domain.LoadRun(", "s.domain.Respond("],
        GO,
        None,
    ),
    (
        "langs/rust/leangage/src/service.rs",
        ["K::run(", "K::load_run(", "K::respond("],
        RUST,
        None,
    ),
    (
        "langs/python/src/leangage/service.py",
        ["run(actor, snap, cmd)", "load_run(actor, rows, cmd)", "api.respond("],
        PYTHON,
        None,
    ),
    (
        "langs/rust/leangage/src/json_text.rs",
        ["serde_json::Deserializer::from_slice(", "deserializer.end()", "deserialize_any("],
        RUST_TEXT,
        None,
    ),
    (
        "langs/python/src/leangage/json_text.py",
        [
            "DECODER = json.JSONDecoder(", "DECODER.decode(",
            "object_pairs_hook=", "parse_int=", "parse_float=", "parse_constant=",
        ],
        PYTHON_TEXT,
        None,
    ),
    (
        "langs/go/leangage/json_text.go",
        [
            "jsontext.NewDecoder(", "decoder.ReadToken()", "decoder.ReadValue()",
            "jsontext.AllowDuplicateNames(true)", "utf8.Valid(",
        ],
        GO_TEXT,
        None,
    ),
]  # fmt: skip

# The files that read a JSON text with the JSON library, the last 3 of `FILES`.
CONVERSIONS = 3

# Startup and engine code contain exit codes and SQLSTATEs. Check only the wiring.
SERVERS = {
    **{
        f"samples/rust/{app.lower()}/src/main.rs": [
            f"PgEngine::<Served<{app}>>",
            f"MemoryEngine::<Served<{app}>>",
            f"cli::serve::<Served<{app}>, Served<{app}>, _>",
        ]
        for app in ("Calculator", "Notes")
    },
    "langs/python/src/leangage/server.py": [
        "http_format.maxBody(",
        "handle(engine, api, verifier,",
        "readiness(engine)",
    ],
    "samples/rust/cli.rs": [
        "rpc_router_with_verifier::<K, A, E>",
        "ready_router::<K, E>",
        "max_body_bytes()",
    ],
    "samples/python/calculator/leangage_calculator/__main__.py": [
        "MemoryEngine(SERVICE.storage.kernel)",
        "PgEngine.connect(SERVICE.storage,",
        "httpd = serve(",
        "SERVICE.api,",
    ],
    "samples/go/calculator/cmd/leangage-calculator/main.go": [
        "service := calculator.NewService()",
        "pg.Connect(service,",
        "leangage.NewMemoryEngine(service)",
        "leangage.RpcHandlerWithVerifier(engine, service, verifier, leangage.MaxBodyBytes())",
        "leangage.ReadyHandler(engine)",
    ],
}
ENGINES = {
    "langs/rust/leangage-pg/src/lib.rs": ["K::load_transition(", "K::transition("],
    "langs/python/src/leangage/pg/__init__.py": [
        "self._storage.load_transition(",
        "self._kernel.transition(",
    ],
    "langs/go/leangage/pg/pg.go": ["service.LoadTransition(", "k.Transition("],
}


def main() -> None:
    problems = []
    wiring = [(name, calls, [], None) for name, calls in (SERVERS | ENGINES).items()]
    for name, required, forbidden, end in FILES + wiring:
        text = (ROOT / name).read_text()
        if end is not None:
            text = text.split(end)[0]
        for call in required:
            if call not in text:
                problems.append(f"{name}: no call of {call}")
        for number, line in enumerate(text.splitlines(), 1):
            for pattern, what in forbidden:
                if re.search(pattern, line):
                    problems.append(f"{name}:{number}: {what}: {line.strip()}")
    for problem in problems:
        print(problem)
    if problems:
        sys.exit(1)
    print(
        f"{len(FILES) - CONVERSIONS} files of the request path call the generated functions, "
        f"{CONVERSIONS} read the JSON text with the library, "
        f"{len(SERVERS)} servers and {len(ENGINES)} PostgreSQL engines use the service adapters"
    )


main()
