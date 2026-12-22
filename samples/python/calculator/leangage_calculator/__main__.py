import os
import signal
import sys
import threading
import time

from leangage import Claims, Engine, EngineError, MemoryEngine, issue, serve
from leangage.pg import PgEngine, lockdown

from leangage_calculator import SERVICE, STORAGE

# Connections of the PostgreSQL engine's pool.
POOL_SIZE = 16
U64_MAX = (1 << 64) - 1


def required(name: str) -> str:
    value = os.environ.get(name)
    if value is None:
        print(f"{name} is required", file=sys.stderr)
        sys.exit(255)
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
        host, sep, rest = addr[1:].partition("]:")
        if not sep or not host or "[" in host or "]" in host:
            return None
        port_str = rest
    else:
        host, sep, port_str = addr.rpartition(":")
        if not sep or ":" in host:
            return None
    if not (port_str and port_str.isascii() and port_str.isdigit()):
        return None
    port = int(port_str)
    if port > 65535:
        return None
    return host, port


def main() -> None:
    secret = required("LEANGAGE_SECRET").encode()
    who = os.environ.get("LEANGAGE_ISSUE")
    if who is not None:
        org_text, sep, user_text = who.partition(":")
        org = parse_u64(org_text) if sep else None
        user = parse_u64(user_text) if sep else None
        if org is None or user is None:
            print("LEANGAGE_ISSUE must be <org>:<user>", file=sys.stderr)
            sys.exit(252)
        print(issue(secret, Claims(org, user, max(int(time.time()), 0) + 86_400)))
        return
    database = os.environ.get("LEANGAGE_DATABASE_URL")
    roles = os.environ.get("LEANGAGE_LOCKDOWN")
    if roles is not None:
        owner, colon, engine_role = roles.partition(":")
        if database is None or not colon:
            print(
                "LEANGAGE_LOCKDOWN=<owner>:<engine role> needs LEANGAGE_DATABASE_URL",
                file=sys.stderr,
            )
            sys.exit(252)
        try:
            lockdown(STORAGE, database, owner, engine_role)
        except EngineError as e:
            print(f"lockdown: {e}", file=sys.stderr)
            sys.exit(255)
        return
    listen = parse_listen(required("LEANGAGE_LISTEN"))
    if listen is None:
        print(
            "LEANGAGE_LISTEN must be <host>:<port> or [<ipv6>]:<port>", file=sys.stderr
        )
        sys.exit(252)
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
            print(f"LEANGAGE_DATABASE_URL: {e}", file=sys.stderr)
            sys.exit(255)
    httpd = serve(engine, SERVICE.api, secret, host, port)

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
