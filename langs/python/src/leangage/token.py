"""Bearer tokens: `v1.<tenant>.<user>.<expiry unix seconds>.<hex hmac-sha256>`.

The tag signs every byte before the last dot. The bytes are written by functions generated from
`langs/lean/Leangage/Token.lean` (`leangage.gen.token_format`), and the `Authorization` header is
read by `leangage.gen.http_format.authenticate`, generated from `langs/lean/Leangage/Http.lean`.
This module computes and compares the tag.

A secret is a key of HMAC-SHA256: at least 32 random bytes. An empty one signs what anyone can sign,
and every function that takes a secret raises `ValueError` on it.
"""

import hashlib
import hmac
import threading
from collections.abc import Sequence
from dataclasses import dataclass

from leanfran import Err

from leangage.gen import http_format, token_format


@dataclass(frozen=True)
class Claims:
    tenant: int
    user: int
    expiry: int


def _nonempty(secret: bytes) -> bytes:
    if not secret:
        raise ValueError("the secret is empty")
    return secret


def _tag(secret: bytes, payload: bytes) -> bytes:
    return hmac.new(secret, payload, hashlib.sha256).digest()


def issue(secret: bytes, claims: Claims) -> str:
    _nonempty(secret)
    payload = token_format.encodePayload(claims.tenant, claims.user, claims.expiry)
    return bytes(
        token_format.join(payload, list(_tag(secret, bytes(payload))))
    ).decode()


def admit(secret: bytes, header: str | None) -> Claims | http_format.Response:
    """The claims of the token in the `Authorization` header when its tag is the HMAC of its
    payload, or the answer to the request. The expiry is checked by the kernel's `request`."""
    return _admit([_nonempty(secret)], header)


def _admit(secrets: list[bytes], header: str | None) -> Claims | http_format.Response:
    """`admit` with the tag of any of `secrets`."""
    read = http_format.authenticate(header)
    if isinstance(read, Err):
        return read.error
    bearer = read.value
    payload, tag = bytes(bearer.payload), bytes(bearer.sig)
    if not any(hmac.compare_digest(_tag(secret, payload), tag) for secret in secrets):
        return http_format.failed(http_format.Failure.badSignature)
    return Claims(bearer.tenant, bearer.user, bearer.exp)


class Verifier:
    """Admits the headers signed with `secret`, or with one of `previous` while tokens signed with
    them are still in use.

    A header that it accepted is remembered by its exact text with its claims, and a later
    request with the same header gets them without a second reading.
    """

    REMEMBERED = 4096

    def __init__(self, secret: bytes, previous: Sequence[bytes] = ()) -> None:
        self._secrets = [_nonempty(s) for s in (secret, *previous)]
        self._accepted: dict[str, Claims] = {}
        self._lock = threading.Lock()

    def admit(self, header: str | None) -> Claims | http_format.Response:
        if header is None:
            return _admit(self._secrets, None)
        with self._lock:
            claims = self._accepted.get(header)
        if claims is not None:
            return claims
        answer = _admit(self._secrets, header)
        if isinstance(answer, Claims):
            with self._lock:
                if len(self._accepted) >= self.REMEMBERED:
                    self._accepted.clear()
                self._accepted[header] = answer
        return answer
