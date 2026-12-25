"""The replies the memory engine keeps, and when it is ready."""

import pytest
from leangage import IdempotencyConflict, MemoryEngine
from pg_common import CELLS, Add, actor


def keyed(engine: MemoryEngine, tenant: int, key: str, cmd: Add) -> int:
    return engine.execute_idempotent(actor(tenant), "", key, repr(cmd).encode(), cmd)


def test_keeps_the_replies_used_last() -> None:
    engine = MemoryEngine(CELLS.kernel, max_replies=2)
    one = Add(0, 1)
    assert keyed(engine, 1, "a", one) == 1
    assert keyed(engine, 1, "b", one) == 2
    assert keyed(engine, 1, "a", one) == 1, "replayed"
    assert keyed(engine, 1, "c", one) == 3, "forgets b"
    assert keyed(engine, 2, "x", one) == 1, "another tenant"
    assert keyed(engine, 2, "y", one) == 2
    assert keyed(engine, 1, "a", one) == 1, "replayed"
    with pytest.raises(IdempotencyConflict):
        keyed(engine, 1, "c", Add(0, 2))
    assert keyed(engine, 1, "b", one) == 4, "runs again"


def test_keeps_no_reply_with_zero() -> None:
    engine = MemoryEngine(CELLS.kernel, max_replies=0)
    assert [keyed(engine, 1, "a", Add(0, 1)) for _ in range(2)] == [1, 2]
    with pytest.raises(ValueError):
        MemoryEngine(CELLS.kernel, max_replies=-1)


def test_ready_after_a_command_that_fails() -> None:
    engine = MemoryEngine(CELLS.kernel)
    assert engine.ready()
    with pytest.raises(ValueError):
        engine.execute(actor(1), object())
    assert engine.ready()
    assert engine.execute(actor(1), Add(0, 1)) == 1
