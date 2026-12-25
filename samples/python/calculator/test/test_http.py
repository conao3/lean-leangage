"""`POST /rpc` answers each request with the status and body of the Rust server."""

import json
import time
from typing import Any

from leangage import (
    Broken,
    Claims,
    CommitUnknown,
    DatabaseError,
    IdempotencyConflict,
    MemoryEngine,
    RetriesExhausted,
    Verifier,
    handle,
    issue,
)
from leangage_calculator import SERVICE

SECRET = b"secret"


class Failing:
    """An engine whose every request fails with `error`."""

    def __init__(self, error: Exception) -> None:
        self.error = error

    def execute(self, actor: Any, cmd: Any) -> Any:
        raise self.error

    def execute_idempotent(
        self, actor: Any, scope: str, key: str, fingerprint: bytes, cmd: Any
    ) -> Any:
        raise self.error


def post(
    engine: Any, authorization: str | None, body: bytes, key: str | None = None
) -> tuple[int, bytes]:
    headers = {}
    if authorization is not None:
        headers["Authorization"] = authorization
    if key is not None:
        headers["Idempotency-Key"] = key
    answer = handle(engine, SERVICE.api, Verifier(SECRET), headers, body)
    return answer.status, bytes(answer.body)


def bearer(secret: bytes, expiry: int) -> str:
    return f"Bearer {issue(secret, Claims(1, 7, expiry))}"


def test_engine_failures_have_the_statuses_of_the_rust_server() -> None:
    good = bearer(SECRET, int(time.time()) + 600)
    for error, status, body in [
        (IdempotencyConflict(), 422, b'{"error":"idempotency key reused"}'),
        (RetriesExhausted(), 503, b'{"error":"retries exhausted"}'),
        (DatabaseError("x"), 503, b'{"error":"database error"}'),
        (CommitUnknown(), 500, b'{"error":"commit outcome unknown"}'),
        (Broken("x"), 500, b'{"error":"engine error"}'),
    ]:
        assert post(Failing(error), good, b'{"cmd":"get"}') == (status, body), error


def test_statuses_and_bodies() -> None:
    engine = MemoryEngine(SERVICE.storage.kernel)
    now = int(time.time())
    good = bearer(SECRET, now + 600)
    not_a_command = b'{"error":"not a calculator command"}'
    bad_value = b'{"error":"`value` must be an integer below 2^64"}'
    for authorization, key, body, status, want in [
        (None, None, b"{", 401, b'{"error":"missing authorization header"}'),
        (good[7:], None, b"{", 401, b'{"error":"authorization is not a bearer token"}'),
        ("Bearer v1.1.1", None, b"{", 401, b'{"error":"malformed token"}'),
        (bearer(b"other", now + 600), None, b"{", 401, b'{"error":"bad token signature"}'),
        (bearer(b"other", 1), None, b"{", 401, b'{"error":"bad token signature"}'),
        (bearer(SECRET, 1), None, b"{", 401, b'{"error":"token expired"}'),
        (good, None, b'{"cmd":"set","value":6}', 200, b'{"value":6}'),
        (good, None, b' { "value" : 7 , "cmd" : "set" } ', 200, b'{"value":7}'),
        (good, None, b'{"cmd":"apply","op":"mul","arg":6}', 200, b'{"value":42}'),
        (good, None, b'{"cmd":"get"}', 200, b'{"value":42}'),
        (good, None, b'{"cmd":"apply","op":"div","arg":0}', 422, b'{"error":"division_by_zero"}'),
        (good, "k", b'{"cmd":"apply","op":"add","arg":1}', 200, b'{"value":43}'),
        (good, "k", b'{"cmd":"apply","op":"add","arg":1}', 200, b'{"value":43}'),
        (good, "k", b'{"cmd":"apply","op":"add","arg":2}', 422, b'{"error":"idempotency key reused"}'),
        (good, None, b"{", 400, b'{"error":"body is not JSON"}'),
        (good, None, b'{"cmd":"get"} x', 400, b'{"error":"body is not JSON"}'),
        (good, None, b"\xff\xfe", 400, b'{"error":"body is not JSON"}'),
        (good, None, b'{"cmd":"set"}', 400, not_a_command),
        (good, None, b'{"cmd":"set","value":6,"arg":1}', 400, not_a_command),
        (good, None, b'{"cmd":"get","cmd":"get"}', 400, not_a_command),
        (good, None, b'{"cmd":"apply","op":"pow","arg":1}', 400, not_a_command),
        (good, None, b"[]", 400, not_a_command),
        (good, None, b'{"CMD":"get"}', 400, b'{"error":"missing field `cmd`"}'),
        (good, None, b'{"cmd":"set","value":6.0}', 400, bad_value),
        (good, None, b'{"cmd":"set","value":18446744073709551616}', 400, bad_value),
        (good, None, b'{"cmd":"apply","op":"add","arg":-1}', 400, b'{"error":"`arg` must be an integer below 2^64"}'),
    ]:  # fmt: skip
        assert post(engine, authorization, body, key) == (status, want), body


def test_a_deep_body_is_refused() -> None:
    """A body of nothing but `[` is answered, and so is one nested 10,000 deep."""
    good = bearer(SECRET, int(time.time()) + 600)
    engine = MemoryEngine(SERVICE.storage.kernel)
    assert post(engine, good, b"[" * 20_000) == (400, b'{"error":"body is not JSON"}')
    body = b"[" * 10_000 + b"]" * 10_000
    # CPython's JSON recursion limit depends on the version and available stack.
    try:
        json.loads(body)
    except RecursionError:
        expected = b'{"error":"body is not JSON"}'
    else:
        expected = b'{"error":"not a calculator command"}'
    assert post(engine, good, body) == (400, expected)


def test_flat_ten_thousand_element_array_is_refused() -> None:
    good = bearer(SECRET, int(time.time()) + 600)
    engine = MemoryEngine(SERVICE.storage.kernel)
    flat = b"[" + b",".join(b"0" for _ in range(10_000)) + b"]"
    assert post(engine, good, flat) == (
        400,
        b'{"error":"not a calculator command"}',
    )


def test_transport_conformance_cases() -> None:
    import socket
    import threading
    from pathlib import Path

    from leangage import serve

    cases_path = Path(__file__).parents[4] / "testdata" / "http-cases.txt"
    engine = MemoryEngine(SERVICE.storage.kernel)
    httpd = serve(engine, SERVICE.api, SECRET, "127.0.0.1", 0, max_body_bytes=64)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    try:
        addr = httpd.server_address[:2]
        valid_tok = issue(SECRET, Claims(1, 7, int(time.time()) + 600))
        expired_tok = issue(SECRET, Claims(1, 7, 1))
        for raw_line in cases_path.read_text(encoding="utf-8").splitlines():
            line = raw_line.strip()
            if not line or line.startswith("#"):
                continue
            parts = [p.strip() for p in line.split("|")]
            case_id, req_line, auth_kind, body_kind, key_kind, status_s, want_body = (
                parts
            )
            want_status = int(status_s)
            raw = bytearray(
                f"{req_line} HTTP/1.1\r\nHost: x\r\nConnection: close\r\n".encode()
            )
            if auth_kind == "valid":
                raw += f"Authorization: Bearer {valid_tok}\r\n".encode()
            elif auth_kind == "expired":
                raw += f"Authorization: Bearer {expired_tok}\r\n".encode()
            elif auth_kind == "non-ascii":
                raw += b"Authorization: Bearer \xff\r\n"
            elif auth_kind == "duplicate":
                raw += f"Authorization: Bearer {valid_tok}\r\n".encode() * 2
            elif auth_kind != "none":
                raise ValueError(auth_kind)

            if key_kind == "non-ascii":
                raw += b"Idempotency-Key: k\xff\r\n"
            elif key_kind == "nul":
                raw += b"Idempotency-Key: k\x00v\r\n"
            elif key_kind == "duplicate":
                raw += b"Idempotency-Key: a\r\nIdempotency-Key: b\r\n"
            elif key_kind == "empty":
                raw += b"Idempotency-Key: \r\n"
            elif key_kind == "ok":
                raw += b"Idempotency-Key: ok-1\r\n"
            elif key_kind in ("longest", "long"):
                length = 255 if key_kind == "longest" else 256
                raw += b"Idempotency-Key: " + b"k" * length + b"\r\n"
            elif key_kind != "none":
                raise ValueError(key_kind)

            if body_kind == "empty":
                payload = b""
            elif body_kind == "valid":
                payload = b'{"cmd":"apply","op":"add","arg":1}'
            elif body_kind == "oversized":
                payload = b'{"cmd":"set","value":1' + (b" " * 80) + b"}"
            elif body_kind == "dup-cl":
                payload = b""
                raw += (
                    b"Content-Length: 34\r\nContent-Length: 2\r\n\r\n"
                    b'{"cmd":"apply","op":"add","arg":1}'
                )
            else:
                raise ValueError(body_kind)

            if body_kind != "dup-cl":
                if payload:
                    raw += f"Content-Type: application/json\r\nContent-Length: {len(payload)}\r\n".encode()
                raw += b"\r\n" + payload

            runs = 2 if key_kind == "ok" else 1
            for _ in range(runs):
                with socket.create_connection(addr, timeout=10.0) as sock:
                    sock.sendall(bytes(raw))
                    buf = bytearray()
                    while chunk := sock.recv(65536):
                        buf += chunk
                head, _, body = bytes(buf).partition(b"\r\n\r\n")
                got_status = int(head.splitlines()[0].split()[1])
                got_body = body.decode("utf-8", errors="replace")
                assert got_status == want_status, (case_id, got_status, got_body)
                if want_body != "*":
                    assert got_body == want_body, (case_id, got_body)
    finally:
        httpd.shutdown()
        httpd.server_close()
