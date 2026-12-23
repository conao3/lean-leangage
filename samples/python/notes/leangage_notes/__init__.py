"""The notes: the kernel is `samples/lean/Notes/Kernel.lean` and its tables
`samples/lean/Notes/Store.lean`, generated to `kernel.py` and `store.py`.

Its `transition` is the kernel's `handle` behind the guard of `langs/lean/Leangage/Authz.lean`.
"""

import json

from leanfran import Err, Local
from leangage import Kernel, Refused, Storage

from leangage_notes.gen import kernel, store

Guarded = kernel.Leangage_Authz_Guarded_Notes_Kernel_Error


def refusal_name(refusal: Guarded) -> str:
    """The name of a refusal: the guard's, or the kernel's."""
    match refusal:
        case kernel.Leangage_Authz_Guarded_Notes_Kernel_Error_denied():
            return "denied"
        case kernel.Leangage_Authz_Guarded_Notes_Kernel_Error_app(
            e=kernel.Error.notFound
        ):
            return "not_found"
        case kernel.Leangage_Authz_Guarded_Notes_Kernel_Error_app(
            e=kernel.Error.badText
        ):
            return "bad_text"
    raise ValueError(refusal)


def _transition(
    actor: kernel.Principal, snap: Local | kernel.Snapshot, cmd: kernel.Command
) -> tuple[list[kernel.Write], kernel.Reply]:
    result = kernel.transition.local(actor, snap, cmd).get()
    if isinstance(result, Err):
        raise Refused(result.error)
    return result.value


def _apply(snap: Local | kernel.Snapshot, writes: list[kernel.Write]) -> Local:
    return kernel.apply.local(snap.take() if isinstance(snap, Local) else snap, writes)


KERNEL = Kernel(
    init=kernel.init.local,
    tenant=kernel.tenant,
    transition=_transition,
    apply=_apply,
    read_only=kernel.readOnly,
)


def _encode_reply(reply: kernel.Reply) -> bytes:
    match reply:
        case kernel.Reply_done():
            payload: dict[str, object] = {"k": "done"}
        case kernel.Reply_found(n=n):
            payload = {
                "k": "found",
                "n": [n.id, n.owner, n.shared, n.body],
            }
        case kernel.Reply_notes(ns=ns):
            payload = {
                "k": "notes",
                "ns": [[n.id, n.owner, n.shared, n.body] for n in ns],
            }
        case kernel.Reply_members(ms=ms):
            payload = {
                "k": "members",
                "ms": [[m.user, m.admin] for m in ms],
            }
        case _:
            raise ValueError(reply)
    return json.dumps(payload).encode()


def _decode_reply(data: bytes) -> kernel.Reply | None:
    try:
        payload = json.loads(data.decode())
        match payload.get("k"):
            case "done":
                return kernel.Reply_done()
            case "found":
                i, o, s, b = payload["n"]
                return kernel.Reply_found(
                    n=kernel.Note(id=i, owner=o, shared=s, body=b)
                )
            case "notes":
                return kernel.Reply_notes(
                    ns=[
                        kernel.Note(id=i, owner=o, shared=s, body=b)
                        for i, o, s, b in payload["ns"]
                    ]
                )
            case "members":
                return kernel.Reply_members(
                    ms=[kernel.Member(user=u, admin=a) for u, a in payload["ms"]]
                )
    except (KeyError, TypeError, UnicodeDecodeError, ValueError):
        return None
    return None


STORAGE = Storage(
    kernel=KERNEL,
    tables=store.tables,
    load=store.load,
    writes=store.writes,
    encode_reply=_encode_reply,
    decode_reply=_decode_reply,
)
