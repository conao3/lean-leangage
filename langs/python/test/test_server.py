import socket
import threading
import time
from collections.abc import Iterator
from typing import Any

import pytest
from leanfran import Err, Ok
from leangage import Api, Claims, issue, serve
from leangage.gen import http_format

SECRET = b"secret"
T = 10.0
UNREADABLE = b'{"error":"request body cannot be read"}'
TOO_LARGE = b'{"error":"request body too large"}'


class Echo:
    def execute(self, actor: Any, cmd: Any) -> Any:
        return cmd

    def execute_idempotent(
        self, actor: Any, scope: str, key: str, fingerprint: bytes, cmd: Any
    ) -> Any:
        return cmd


def echo_api() -> Api:
    def request(tenant: int, user: int, expiry: int, now: int, body: Any) -> Any:
        admitted = http_format.admit(expiry, now, body)
        if isinstance(admitted, Err):
            return admitted
        return Ok(value=type("Call", (), {"actor": tenant, "cmd": admitted.value}))

    def respond(decision: Any) -> http_format.Response:
        return http_format.Response(status=200, body=list(b"{}"))

    return Api(
        request=request,
        respond=respond,
        fingerprint=lambda cmd: repr(cmd).encode(),
        scope=lambda actor: "s",
    )


DEFAULT = http_format.maxBody()


@pytest.fixture(params=[DEFAULT, 2], ids=["default", "limited"])
def address(request: pytest.FixtureRequest) -> Iterator[tuple[str, int]]:
    server = (
        serve(Echo(), echo_api(), SECRET, "127.0.0.1", 0)
        if request.param == DEFAULT
        else serve(
            Echo(), echo_api(), SECRET, "127.0.0.1", 0, max_body_bytes=request.param
        )
    )
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        yield server.server_address[:2]
    finally:
        server.shutdown()
        server.server_close()


def exchange(
    address: tuple[str, int], head: bytes, body: bytes, *, finish_write: bool = False
) -> bytes:
    token = issue(SECRET, Claims(1, 1, int(time.time()) + 600))
    with socket.create_connection(address, timeout=T) as client:
        client.sendall(
            b"POST /rpc HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer "
            + token.encode()
            + b"\r\n"
            + head
            + b"\r\n"
            + body
        )
        if finish_write:
            client.shutdown(socket.SHUT_WR)
        data = b""
        while chunk := client.recv(65536):
            data += chunk
            if b"\r\n\r\n" in data:
                header, _, rest = data.partition(b"\r\n\r\n")
                for line in header.split(b"\r\n"):
                    name, _, value = line.partition(b":")
                    if name.lower() == b"content-length" and len(rest) >= int(value):
                        return data
        return data


def status_and_body(response: bytes) -> tuple[int, bytes]:
    header, _, body = response.partition(b"\r\n\r\n")
    return int(header.split(b" ")[1]), body


@pytest.mark.parametrize(
    "head, body",
    [
        (b"Content-Length: abc\r\n", b"{}"),
        (b"Content-Length: -1\r\n", b"{}"),
        (b"Content-Length: +2\r\n", b"{}"),
        (b"Transfer-Encoding: chunked\r\n", b"2\r\n{}\r\n0\r\n\r\n"),
    ],
)
def test_bad_content_length(address: tuple[str, int], head: bytes, body: bytes) -> None:
    assert status_and_body(exchange(address, head, body)) == (400, UNREADABLE)


def test_content_length(address: tuple[str, int]) -> None:
    assert status_and_body(exchange(address, b"Content-Length: 2\r\n", b"{}")) == (
        200,
        b"{}",
    )
    assert status_and_body(exchange(address, b"", b"")) == (
        400,
        b'{"error":"body is not JSON"}',
    )


def test_short_read(address: tuple[str, int]) -> None:
    response = exchange(address, b"Content-Length: 2\r\n", b"{", finish_write=True)
    assert status_and_body(response) == (400, UNREADABLE)
    assert b"\r\nConnection: close\r\n" in response


@pytest.mark.parametrize("address", [DEFAULT], indirect=True)
def test_default_limit_is_the_generated_one(address: tuple[str, int]) -> None:
    assert DEFAULT == 2 << 20
    longest = b"{}".ljust(DEFAULT)
    head = f"Content-Length: {len(longest)}\r\n".encode()
    assert status_and_body(exchange(address, head, longest)) == (200, b"{}")
    head = f"Content-Length: {DEFAULT + 1}\r\n".encode()
    assert status_and_body(exchange(address, head, b"")) == (413, TOO_LARGE)


def test_none_keeps_unlimited_content_length() -> None:
    server = serve(Echo(), echo_api(), SECRET, "127.0.0.1", 0, max_body_bytes=None)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        body = b"{}".ljust(DEFAULT + 1)
        head = f"Content-Length: {len(body)}\r\n".encode()
        response = exchange(server.server_address[:2], head, body)
        assert status_and_body(response) == (200, b"{}")
    finally:
        server.shutdown()
        server.server_close()


def test_readyz() -> None:
    class Probed(Echo):
        def __init__(self, answer: Any) -> None:
            self.answer = answer

        def ready(self) -> bool:
            if isinstance(self.answer, Exception):
                raise self.answer
            return self.answer

    for engine, expected in [
        (Echo(), (200, b'{"ready":true}')),
        (Probed(True), (200, b'{"ready":true}')),
        (Probed(False), (503, b'{"error":"engine not ready"}')),
    ]:
        server = serve(engine, echo_api(), SECRET, "127.0.0.1", 0)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            with socket.create_connection(
                server.server_address[:2], timeout=T
            ) as client:
                client.sendall(
                    b"GET /readyz HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
                )
                data = b""
                while chunk := client.recv(65536):
                    data += chunk
            assert status_and_body(data) == expected
        finally:
            server.shutdown()
            server.server_close()


@pytest.mark.parametrize("address", [2], indirect=True)
def test_content_length_limit(address: tuple[str, int]) -> None:
    # A size refusal need not wait to receive the declared body.
    response = exchange(address, b"Content-Length: 3\r\n", b"")
    assert status_and_body(response) == (413, TOO_LARGE)
    assert b"\r\nConnection: close\r\n" in response


def test_negative_content_length_limit() -> None:
    with pytest.raises(ValueError, match="nonnegative"):
        serve(Echo(), echo_api(), SECRET, "127.0.0.1", 0, max_body_bytes=-1)


def test_duplicate_content_length_is_refused(address: tuple[str, int]) -> None:
    response = exchange(
        address,
        b"Content-Length: 2\r\nContent-Length: 2\r\n",
        b"{}",
    )
    assert status_and_body(response) == (400, UNREADABLE)
    assert b"\r\nConnection: close\r\n" in response


@pytest.mark.parametrize("address", [2], indirect=True)
def test_unauthenticated_oversized_returns_401_before_body_limit(
    address: tuple[str, int],
) -> None:
    with socket.create_connection(address, timeout=T) as client:
        client.sendall(b"POST /rpc HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n")
        data = b""
        while chunk := client.recv(65536):
            data += chunk
    assert status_and_body(data) == (
        401,
        b'{"error":"missing authorization header"}',
    )


def test_get_rpc_returns_405(address: tuple[str, int]) -> None:
    with socket.create_connection(address, timeout=T) as client:
        client.sendall(b"GET /rpc HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
        data = b""
        while chunk := client.recv(65536):
            data += chunk
    assert status_and_body(data) == (405, b"")
    assert b"\r\nAllow: POST\r\n" in data


def test_stopped_and_unexpected_errors() -> None:
    from leangage import EngineError, Stopped, Verifier, handle

    class CustomEngineError(EngineError):
        pass

    class Boom:
        def __init__(self, exc: Exception) -> None:
            self.exc = exc

        def execute(self, actor: Any, cmd: Any) -> Any:
            raise self.exc

        def execute_idempotent(
            self, actor: Any, scope: str, key: str, fingerprint: bytes, cmd: Any
        ) -> Any:
            raise self.exc

    token = issue(SECRET, Claims(1, 1, int(time.time()) + 600))
    headers = {"Authorization": f"Bearer {token}"}
    stopped_ans = handle(Boom(Stopped()), echo_api(), Verifier(SECRET), headers, b"{}")
    assert (stopped_ans.status, bytes(stopped_ans.body)) == (
        503,
        b'{"error":"engine stopped"}',
    )
    unknown_ans = handle(
        Boom(CustomEngineError("x")), echo_api(), Verifier(SECRET), headers, b"{}"
    )
    assert (unknown_ans.status, bytes(unknown_ans.body)) == (
        500,
        b'{"error":"engine error"}',
    )

    server = serve(Boom(RuntimeError("boom")), echo_api(), SECRET, "127.0.0.1", 0)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        resp = exchange(server.server_address[:2], b"Content-Length: 2\r\n", b"{}")
        assert status_and_body(resp) == (500, b'{"error":"engine error"}')
        assert b"\r\nConnection: close\r\n" in resp
    finally:
        server.shutdown()
        server.server_close()
