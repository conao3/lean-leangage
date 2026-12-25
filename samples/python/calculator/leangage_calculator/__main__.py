import os
import signal
import sys
import threading
import time
from typing import NoReturn

from leangage import Claims, Engine, EngineError, MemoryEngine, issue, serve
from leangage.pg import PgEngine, lockdown

from leangage_calculator import SERVICE, STORAGE

# Connections of the PostgreSQL engine's pool.
POOL_SIZE = 16
U64_MAX = (1 << 64) - 1
# The seconds an issued token is valid for unless `LEANGAGE_ISSUE_TTL` says otherwise.
ISSUE_TTL = 86_400

# Exit codes: an environment variable set to a malformed value; one that is required and missing, or
# set to nothing; a server or a task that fails to run.
MALFORMED = 252
MISSING = 253
FAILED = 255


def fail(code: int, message: str) -> NoReturn:
    print(message, file=sys.stderr)
    sys.exit(code)


def optional(name: str) -> str | None:
    """The value of an environment variable, which may be unset but not empty."""
    value = os.environ.get(name)
    if value == "":
        fail(MISSING, f"{name} is empty")
    return value


def required(name: str) -> str:
    value = optional(name)
    if value is None:
        fail(MISSING, f"{name} is required")
    return value


def parse_u64(text: str) -> int | None:
    if not (text and text.isascii() and text.isdigit()):
        return None
    val = int(text)
    if val > U64_MAX:
        return None
    return val


def parse_listen(addr: str) -> tuple[str, int] | None:
    if addr.startswith("["):
        host, _, rest = addr[1:].partition("]:")
        if ":" not in host or "[" in host or "]" in host:
            return None
        port_str = rest
    else:
        host, sep, port_str = addr.rpartition(":")
        if not sep or any(c in host for c in ":[]"):
            return None
    if not (port_str and port_str.isascii() and port_str.isdigit()):
        return None
    port = int(port_str)
    if port > 65535:
        return None
    return host, port


def main() -> None:
    secret = os.fsencode(required("LEANGAGE_SECRET"))
    who = optional("LEANGAGE_ISSUE")
    if who is not None:
        org_text, sep, user_text = who.partition(":")
        org = parse_u64(org_text) if sep else None
        user = parse_u64(user_text) if sep else None
        if org is None or user is None:
            fail(MALFORMED, "LEANGAGE_ISSUE must be <org>:<user>")
        text = optional("LEANGAGE_ISSUE_TTL")
        ttl = ISSUE_TTL if text is None else parse_u64(text)
        if not ttl:
            fail(MALFORMED, "LEANGAGE_ISSUE_TTL must be a number of seconds above 0")
        expiry = min(max(int(time.time()), 0) + ttl, U64_MAX)
        print(issue(secret, Claims(org, user, expiry)))
        return
    database = optional("LEANGAGE_DATABASE_URL")
    roles = optional("LEANGAGE_LOCKDOWN")
    if roles is not None:
        owner, colon, engine_role = roles.partition(":")
        if not colon:
            fail(MALFORMED, "LEANGAGE_LOCKDOWN must be <owner>:<engine role>")
        if database is None:
            fail(MISSING, "LEANGAGE_LOCKDOWN needs LEANGAGE_DATABASE_URL")
        try:
            lockdown(STORAGE, database, owner, engine_role)
        except EngineError as e:
            fail(FAILED, f"lockdown: {e}")
        return
    address = required("LEANGAGE_LISTEN")
    listen = parse_listen(address)
    if listen is None:
        fail(MALFORMED, "LEANGAGE_LISTEN must be <host>:<port> or [<ipv6>]:<port>")
    previous = optional("LEANGAGE_SECRET_PREVIOUS")
    host, port = listen
    engine: Engine
    pg_engine: PgEngine | None = None
    if database is None:
        engine = MemoryEngine(SERVICE.storage.kernel)
    else:
        try:
            pg_engine = PgEngine.connect(SERVICE.storage, database, POOL_SIZE)
            engine = pg_engine
        except EngineError as e:
            fail(FAILED, f"LEANGAGE_DATABASE_URL: {e}")
    try:
        httpd = serve(
            engine,
            SERVICE.api,
            secret,
            host,
            port,
            previous_secrets=[] if previous is None else [os.fsencode(previous)],
        )
    except OSError as e:
        fail(FAILED, f"LEANGAGE_LISTEN={address}: {e}")

    def _stop(_signum: int, _frame: object) -> None:
        threading.Thread(target=httpd.shutdown, daemon=True).start()

    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, _stop)
    try:
        httpd.serve_forever()
    finally:
        httpd.server_close()
        if pg_engine is not None:
            pg_engine.close()


if __name__ == "__main__":
    main()
