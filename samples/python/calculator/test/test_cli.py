"""CLI argument validation, IPv6 binding, and graceful shutdown on SIGTERM."""

import http.client
import os
import signal
import socket
import subprocess
import sys
import threading
import time

import pytest
from leangage import MemoryEngine, serve
from leangage_calculator import SERVICE

PYTHON_CLI = [sys.executable, "-m", "leangage_calculator"]
SECRET = "secret"


def rust_cli() -> list[str]:
    return [os.environ["LEANGAGE_RUST_CALCULATOR"]]


@pytest.mark.parametrize(
    "bad_issue",
    [
        "\uff11:\uff12",
        "18446744073709551616:1",
        "1:18446744073709551616",
        "1",
        ":1",
        "1:",
        "-1:1",
        "1:abc",
    ],
)
def test_issue_rejects_invalid_principals(bad_issue: str) -> None:
    for argv in (PYTHON_CLI, rust_cli()):
        env = {**os.environ, "LEANGAGE_SECRET": SECRET, "LEANGAGE_ISSUE": bad_issue}
        res = subprocess.run(argv, env=env, capture_output=True, text=True, check=False)
        assert res.returncode == 252, (argv, bad_issue, res.stderr)
        assert "LEANGAGE_ISSUE" in res.stderr


def test_issue_accepts_u64_bounds() -> None:
    for argv in (PYTHON_CLI, rust_cli()):
        env = {
            **os.environ,
            "LEANGAGE_SECRET": SECRET,
            "LEANGAGE_ISSUE": "0:18446744073709551615",
        }
        res = subprocess.run(argv, env=env, capture_output=True, text=True, check=True)
        assert res.stdout.strip().startswith("v1.0.18446744073709551615.")


@pytest.mark.parametrize(
    "bad_listen",
    [
        "127.0.0.1",
        "127.0.0.1:abc",
        "127.0.0.1:65536",
        "127.0.0.1:-1",
        "::1:8080",
        "[::1",
        "[::1]:",
        "[]:8080",
    ],
)
def test_python_listen_rejects_invalid_addresses(bad_listen: str) -> None:
    env = {**os.environ, "LEANGAGE_SECRET": SECRET, "LEANGAGE_LISTEN": bad_listen}
    env.pop("LEANGAGE_ISSUE", None)
    env.pop("LEANGAGE_LOCKDOWN", None)
    env.pop("LEANGAGE_DATABASE_URL", None)
    res = subprocess.run(
        PYTHON_CLI, env=env, capture_output=True, text=True, check=False
    )
    assert res.returncode == 252, (bad_listen, res.stderr)
    assert "LEANGAGE_LISTEN" in res.stderr


def _has_ipv6_loopback() -> bool:
    try:
        with socket.socket(socket.AF_INET6, socket.SOCK_STREAM) as s:
            s.bind(("::1", 0))
            return True
    except OSError:
        return False


@pytest.mark.skipif(not _has_ipv6_loopback(), reason="IPv6 loopback unavailable")
def test_python_serve_binds_ipv6_loopback() -> None:
    engine = MemoryEngine(SERVICE.storage.kernel)
    httpd = serve(engine, SERVICE.api, SECRET.encode(), "::1", 0)
    assert httpd.timeout is None or isinstance(httpd.timeout, (int, float))
    assert httpd.RequestHandlerClass.timeout == 30
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    try:
        port = httpd.server_address[1]
        conn = http.client.HTTPConnection("::1", port, timeout=5)
        conn.request("GET", "/healthz")
        resp = conn.getresponse()
        assert (resp.status, resp.read()) == (200, b"ok")
        conn.close()
    finally:
        httpd.shutdown()
        httpd.server_close()


def _free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def test_sigterm_graceful_shutdown() -> None:
    for argv in (PYTHON_CLI, rust_cli()):
        port = _free_port()
        env = {
            **os.environ,
            "LEANGAGE_SECRET": SECRET,
            "LEANGAGE_LISTEN": f"127.0.0.1:{port}",
        }
        env.pop("LEANGAGE_ISSUE", None)
        env.pop("LEANGAGE_LOCKDOWN", None)
        env.pop("LEANGAGE_DATABASE_URL", None)
        proc = subprocess.Popen(argv, env=env)
        try:
            deadline = time.monotonic() + 15
            while True:
                try:
                    with socket.create_connection(("127.0.0.1", port), timeout=1):
                        break
                except OSError:
                    assert proc.poll() is None
                    assert time.monotonic() < deadline
                    time.sleep(0.02)
            conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
            conn.request("GET", "/healthz")
            resp = conn.getresponse()
            assert (resp.status, resp.read()) == (200, b"ok")
            conn.close()
            proc.send_signal(signal.SIGTERM)
            assert proc.wait(timeout=10) == 0
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
