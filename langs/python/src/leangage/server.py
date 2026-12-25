"""The HTTP server: `POST /rpc` answered by `leangage.http.handle`, `GET /readyz` answered by
`leangage.http.readiness`, and `GET /healthz`."""

import socket
from collections.abc import Sequence
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from sys import maxsize
from typing import Any

from leangage.engine import Engine
from leangage.gen import http_format
from leangage.http import Api, admit_header, handle, header_state, readiness
from leangage.token import Verifier

# The bytes of the longest body a server reads unless it is given another limit: 2 MiB.
MAX_BODY_BYTES: int = http_format.maxBody()


def serve(
    engine: Engine,
    api: Api,
    secret: bytes,
    host: str,
    port: int,
    *,
    max_body_bytes: int | None = MAX_BODY_BYTES,
    previous_secrets: Sequence[bytes] = (),
) -> ThreadingHTTPServer:
    """Create a server. It answers 413 to a body longer than `max_body_bytes`; `None` sets no
    limit. It admits the tokens signed with `secret` or with one of `previous_secrets`."""
    if max_body_bytes is not None and max_body_bytes < 0:
        raise ValueError("max_body_bytes must be nonnegative")
    verifier = Verifier(secret, previous_secrets)

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        wbufsize = -1
        timeout = 30

        def _send(
            self,
            status: int,
            text: bytes,
            content_type: str,
            *,
            extra_headers: tuple[tuple[str, str], ...] = (),
        ) -> None:
            self.send_response(status)
            for name, val in extra_headers:
                self.send_header(name, val)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(text)))
            if self.close_connection:
                self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(text)

        def do_GET(self) -> None:
            if self.path == "/healthz":
                self._send(HTTPStatus.OK, b"ok", "text/plain")
            elif self.path == "/readyz":
                try:
                    answer = readiness(engine)
                except Exception:  # noqa: BLE001
                    answer = http_format.readiness(False)
                self._send(answer.status, bytes(answer.body), "application/json")
            elif self.path == "/rpc":
                self._send(
                    HTTPStatus.METHOD_NOT_ALLOWED,
                    b"",
                    "text/plain",
                    extra_headers=(("Allow", "POST"),),
                )
            else:
                self._send(HTTPStatus.NOT_FOUND, b"", "text/plain")

        def _content_length(self) -> int:
            if "Transfer-Encoding" in self.headers:
                raise ValueError("unsupported body framing")
            values = self.headers.get_all("Content-Length")
            if values is None:
                return 0
            if len(values) != 1:
                raise ValueError("duplicate Content-Length")
            text = values[0]
            if not (text.isascii() and text.isdigit()):
                raise ValueError("unsupported body framing")
            return int(text)

        def _framing_ok(self) -> bool:
            if "Transfer-Encoding" in self.headers:
                return False
            values = self.headers.get_all("Content-Length")
            if values is None:
                return True
            return len(values) == 1 and values[0].isascii() and values[0].isdigit()

        def _body(self) -> bytes | http_format.Body | None:
            try:
                length = self._content_length()
                if max_body_bytes is not None and length > max_body_bytes:
                    self.close_connection = True
                    return http_format.Body_tooLarge()
                if length > maxsize:
                    raise ValueError("content length is out of range")
                data = self.rfile.read(length)
                if len(data) == length:
                    return data
            except (OSError, OverflowError, ValueError):
                pass
            self.close_connection = True
            return None

        def do_POST(self) -> None:
            if self.path != "/rpc":
                self.close_connection = True
                self._send(HTTPStatus.NOT_FOUND, b"", "text/plain")
                return
            claims = admit_header(verifier, header_state(self.headers, "Authorization"))
            if isinstance(claims, http_format.Response):
                self.close_connection = True
                self._send(claims.status, bytes(claims.body), "application/json")
                return
            if not self._framing_ok():
                self.close_connection = True
                body: bytes | http_format.Body | None = None
            else:
                body = self._body()
            try:
                answer = handle(engine, api, verifier, self.headers, body)
            except Exception:  # noqa: BLE001
                self.close_connection = True
                answer = http_format.failed(http_format.Failure.broken)
            self._send(answer.status, bytes(answer.body), "application/json")

        def log_message(self, format: str, *args: Any) -> None:
            pass

    class Server(ThreadingHTTPServer):
        address_family = socket.AF_INET6 if ":" in host else socket.AF_INET

    return Server((host, port), Handler)
