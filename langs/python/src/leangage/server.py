"""The HTTP server: `POST /rpc` answered by `leangage.http.handle`, and `GET /healthz`."""

from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from sys import maxsize
from typing import Any

from leangage.engine import Engine
from leangage.gen import http_format
from leangage.http import Api, handle
from leangage.token import Verifier


def serve(
    engine: Engine,
    api: Api,
    secret: bytes,
    host: str,
    port: int,
    *,
    max_body_bytes: int | None = None,
) -> ThreadingHTTPServer:
    """Create a server; by default no application-level body size limit is set."""
    if max_body_bytes is not None and max_body_bytes < 0:
        raise ValueError("max_body_bytes must be nonnegative")
    verifier = Verifier(secret)

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        wbufsize = -1

        def _send(self, status: int, text: bytes, content_type: str) -> None:
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(text)))
            if self.close_connection:
                self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(text)

        def do_GET(self) -> None:
            if self.path == "/healthz":
                self._send(HTTPStatus.OK, b"ok", "text/plain")
            else:
                self._send(HTTPStatus.NOT_FOUND, b"", "text/plain")

        def _content_length(self) -> int:
            text = self.headers.get("Content-Length", "0")
            if "Transfer-Encoding" in self.headers or not (
                text.isascii() and text.isdigit()
            ):
                raise ValueError("unsupported body framing")
            return int(text)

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
            body = self._body()
            if self.path != "/rpc":
                self._send(HTTPStatus.NOT_FOUND, b"", "text/plain")
                return
            try:
                answer = handle(engine, api, verifier, self.headers, body)
            except Exception:
                answer = http_format.failed(http_format.Failure.broken)
            self._send(answer.status, bytes(answer.body), "application/json")

        def log_message(self, format: str, *args: Any) -> None:
            pass

    return ThreadingHTTPServer((host, port), Handler)
