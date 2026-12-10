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


@pytest.fixture
def address() -> Iterator[tuple[str, int]]:
    server = serve(Echo(), echo_api(), SECRET, "127.0.0.1", 0)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        yield server.server_address[:2]
    finally:
        server.shutdown()
        server.server_close()


def exchange(address: tuple[str, int], head: bytes, body: bytes) -> bytes:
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
def test_bad_content_length(
    address: tuple[str, int], head: bytes, body: bytes
) -> None:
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
