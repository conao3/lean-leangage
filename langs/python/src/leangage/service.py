"""Run the generated service through the engine, keeping the domain reply codec for replays."""

from collections.abc import Callable
from dataclasses import dataclass, replace
from typing import Any

from leanfran import Err, Ok

from leangage.engine import Refused, Storage
from leangage.gen.http_format import Response
from leangage.http import Api


@dataclass(frozen=True)
class Service:
    storage: Storage
    api: Api


def service(
    storage: Storage,
    api: Api,
    run: Callable[[Any, Any, Any], Any],
    load_run: Callable[[Any, Any, Any], Any],
) -> Service:
    """Adapt run and loadRun. The engine commits before the handler sends the response."""

    def transition(actor: Any, snap: Any, cmd: Any) -> tuple[Any, Any]:
        decision = run(actor, snap, cmd)
        if isinstance(decision, Err):
            raise Refused(decision.error)
        return decision.value

    def load_transition(actor: Any, rows: Any, cmd: Any) -> Any:
        loaded = load_run(actor, rows, cmd)
        if loaded is None:
            return None
        snap, decision = loaded
        if isinstance(decision, Err):
            return snap, Refused(decision.error)
        return snap, decision.value

    def decode(stored: bytes) -> tuple[Any, Response] | None:
        reply = storage.decode_reply(stored)
        if reply is None:
            return None
        return reply, api.respond(Ok(value=reply))  # pyright: ignore[reportCallIssue]

    def respond(result: Any) -> Response:
        return result.error if isinstance(result, Err) else result.value[1]

    return Service(
        replace(
            storage,
            kernel=replace(storage.kernel, transition=transition),
            load_transition=load_transition,
            encode_reply=lambda pair: storage.encode_reply(pair[0]),
            decode_reply=decode,
        ),
        replace(api, respond=respond),
    )
