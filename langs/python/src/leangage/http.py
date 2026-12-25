"""`POST /rpc`: one kernel command per request.

`handle` passes the request to generated functions and returns what they return. It gives the
`Authorization` header to `Verifier.admit` or `leangage.gen.http_format.authenticateHeader`; it
gives the claims, the time and the body to `Api.request`; it validates `Idempotency-Key` with
`leangage.gen.http_format.idempotencyKey`; it runs the command on the engine; and it gives the
kernel's decision to `Api.respond` and a failure of the engine to `leangage.gen.http_format.failed`.
The status and the body of every answer come from those functions, which are generated from
`langs/lean/Leangage/Http.lean` and from the kernel's module beside it
(`samples/lean/Calculator/Wire.lean`). `readiness` answers `GET /readyz` with what
`leangage.gen.http_format.readiness` makes of the engine's `ready`.
"""

import time
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from leanfran import Err, Ok

from leangage.engine import (
    Broken,
    CommitUnknown,
    DatabaseError,
    Engine,
    EngineError,
    IdempotencyConflict,
    Refused,
    RetriesExhausted,
    Stopped,
)
from leangage.gen import http_format
from leangage.json_text import tokens
from leangage.token import Claims, Verifier


@dataclass(frozen=True)
class Api:
    """A kernel's functions on the wire, each a function generated from Lean.

    `request` takes the tenant, the user and the expiry a checked token claims, the time and the
    body, and returns `Ok` of what the engine runs (a value with the fields `actor` and `cmd`)
    or `Err` of the answer. `respond` takes `Ok` of a reply or `Err` of a refusal and returns the
    answer.
    """

    request: Callable[[int, int, int, int, http_format.Body], Any]
    respond: Callable[[Any], http_format.Response]
    fingerprint: Callable[[Any], Any]
    scope: Callable[[Any], str]


FAILURES: list[tuple[type[EngineError], http_format.Failure]] = [
    (IdempotencyConflict, http_format.Failure.conflict),
    (Stopped, http_format.Failure.stopped),
    (RetriesExhausted, http_format.Failure.retriesExhausted),
    (DatabaseError, http_format.Failure.database),
    (CommitUnknown, http_format.Failure.commitUnknown),
    (Broken, http_format.Failure.broken),
]


def _now() -> int:
    now = int(time.time())
    if now < 0:
        return (1 << 64) - 1
    return now


def _visible(value: str) -> bool:
    return all(ch == "\t" or 0x20 <= ord(ch) <= 0x7E for ch in value)


def header_state(headers: Any, name: str) -> http_format.Header:
    get_all = getattr(headers, "get_all", None)
    if callable(get_all):
        values: Any = get_all(name)
        if not values:
            return http_format.Header_absent()
        if len(values) != 1:
            return http_format.Header_invalid()
        value = values[0]
    else:
        if name not in headers:
            return http_format.Header_absent()
        value = headers.get(name)
        if value is None:
            return http_format.Header_absent()
    if not isinstance(value, str) or not _visible(value):
        return http_format.Header_invalid()
    return http_format.Header_value(s=value)


def admit_header(
    verifier: Verifier, header: http_format.Header
) -> Claims | http_format.Response:
    if isinstance(header, http_format.Header_absent):
        return verifier.admit(None)
    if isinstance(header, http_format.Header_value):
        return verifier.admit(header.s)
    checked = http_format.authenticateHeader(header)
    if isinstance(checked, Err):
        return checked.error
    return http_format.failed(http_format.Failure.broken)


def body_of(data: bytes | None) -> http_format.Body:
    """The body as the generated functions take it; `None` is a body the server could not read."""
    if data is None:
        return http_format.Body_unreadable()
    read = tokens(data)
    if read is None:
        return http_format.Body_notJson()
    return http_format.Body_json(packed=read)


def readiness(engine: Engine) -> http_format.Response:
    """Whether the engine can take a request now: what its method `ready` says. An engine without
    the method is always ready."""
    ready = getattr(engine, "ready", None)
    return http_format.readiness(ready is None or bool(ready()))


def handle(
    engine: Engine,
    api: Api,
    verifier: Verifier,
    headers: Any,
    body: bytes | http_format.Body | None,
) -> http_format.Response:
    """Run a request with raw bytes, an unreadable body, or a transport-classified body."""
    claims = admit_header(verifier, header_state(headers, "Authorization"))
    if not isinstance(claims, Claims):
        return claims
    parsed = body_of(body) if body is None or isinstance(body, bytes) else body
    call = api.request(claims.tenant, claims.user, claims.expiry, _now(), parsed)
    if isinstance(call, Err):
        return call.error
    actor, cmd = call.value.actor, call.value.cmd
    checked_key = http_format.idempotencyKey(header_state(headers, "Idempotency-Key"))
    if isinstance(checked_key, Err):
        return checked_key.error
    key = checked_key.value
    try:
        if key is None:
            reply = engine.execute(actor, cmd)
        else:
            reply = engine.execute_idempotent(
                actor, api.scope(actor), key, bytes(api.fingerprint(cmd)), cmd
            )
    except Refused as e:
        return api.respond(Err(error=e.error))
    except EngineError as e:
        for kind, failure in FAILURES:
            if isinstance(e, kind):
                return http_format.failed(failure)
        return http_format.failed(http_format.Failure.broken)
    return api.respond(Ok(value=reply))  # pyright: ignore[reportCallIssue]
