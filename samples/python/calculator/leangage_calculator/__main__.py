import os
import sys
import time

from leangage import Claims, Engine, EngineError, MemoryEngine, issue, serve
from leangage.pg import PgEngine, lockdown

from leangage_calculator import SERVICE, STORAGE

# Connections of the PostgreSQL engine's pool.
POOL_SIZE = 16


def required(name: str) -> str:
    value = os.environ.get(name)
    if value is None:
        print(f"{name} is required", file=sys.stderr)
        sys.exit(255)
    return value


def main() -> None:
    secret = required("LEANGAGE_SECRET").encode()
    who = os.environ.get("LEANGAGE_ISSUE")
    if who is not None:
        org, _, user = who.partition(":")
        if not (org.isdecimal() and user.isdecimal()):
            print("LEANGAGE_ISSUE must be <org>:<user>", file=sys.stderr)
            sys.exit(252)
        print(issue(secret, Claims(int(org), int(user), int(time.time()) + 86_400)))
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
    engine: Engine
    if database is None:
        engine = MemoryEngine(SERVICE.storage.kernel)
    else:
        try:
            engine = PgEngine.connect(SERVICE.storage, database, POOL_SIZE)
        except EngineError as e:
            print(f"LEANGAGE_DATABASE_URL: {e}", file=sys.stderr)
            sys.exit(255)
    host, _, port = required("LEANGAGE_LISTEN").rpartition(":")
    serve(engine, SERVICE.api, secret, host, int(port)).serve_forever()


if __name__ == "__main__":
    main()
