import pytest
from leangage import Claims, Verifier, admit, issue

CLAIMS = Claims(tenant=12, user=3, expiry=100)

BAD_SIGNATURE = (401, b'{"error":"bad token signature"}')
MALFORMED = (401, b'{"error":"malformed token"}')


def refusal(answer) -> tuple[int, bytes]:
    assert not isinstance(answer, Claims)
    return answer.status, bytes(answer.body)


def test_round_trip() -> None:
    token = issue(b"secret", CLAIMS)
    assert token == (
        "v1.12.3.100.92d8dbd227b10b563128870c7c8bdef0313f9c5ae04a1b121b159d263a14239b"
    )
    assert admit(b"secret", f"Bearer {token}") == CLAIMS


def test_rejects() -> None:
    token = issue(b"secret", CLAIMS)
    assert refusal(admit(b"other", f"Bearer {token}")) == BAD_SIGNATURE
    forged = token.replace("v1.12.", "v1.13.", 1)
    assert refusal(admit(b"secret", f"Bearer {forged}")) == BAD_SIGNATURE
    assert refusal(admit(b"secret", "Bearer v1.012.3.100.00")) == MALFORMED
    assert refusal(admit(b"secret", "Bearer v1.12.3.100")) == MALFORMED
    assert refusal(admit(b"secret", None)) == (
        401,
        b'{"error":"missing authorization header"}',
    )
    assert refusal(admit(b"secret", token)) == (
        401,
        b'{"error":"authorization is not a bearer token"}',
    )


def test_verifier_remembers_only_what_it_accepted() -> None:
    verifier = Verifier(b"secret")
    header = f"Bearer {issue(b'secret', CLAIMS)}"
    assert verifier.admit(header) == CLAIMS
    assert verifier.admit(header) == CLAIMS
    forged = header.replace("v1.12.", "v1.13.", 1)
    for _ in range(2):
        assert refusal(verifier.admit(forged)) == BAD_SIGNATURE


def test_previous_secrets_admit_and_do_not_sign() -> None:
    verifier = Verifier(b"new", [b"old", b"older"])
    for secret in (b"new", b"old", b"older"):
        for _ in range(2):
            assert verifier.admit(f"Bearer {issue(secret, CLAIMS)}") == CLAIMS
    other = verifier.admit(f"Bearer {issue(b'other', CLAIMS)}")
    assert refusal(other) == BAD_SIGNATURE
    old = Verifier(b"new").admit(f"Bearer {issue(b'old', CLAIMS)}")
    assert refusal(old) == BAD_SIGNATURE


def test_empty_secrets_are_refused() -> None:
    for refused in (
        lambda: issue(b"", CLAIMS),
        lambda: admit(b"", "Bearer x"),
        lambda: Verifier(b""),
        lambda: Verifier(b"a", [b""]),
    ):
        with pytest.raises(ValueError):
            refused()


def test_verifier_concurrent_admit() -> None:
    import concurrent.futures

    secret = b"test-secret"
    verifier = Verifier(secret)
    headers = [
        f"Bearer {issue(secret, Claims(i, i + 1, 9_999_999_999))}" for i in range(64)
    ]

    def worker(idx: int) -> bool:
        for j in range(100):
            header = headers[(idx + j) % len(headers)]
            result = verifier.admit(header)
            if not isinstance(result, Claims):
                return False
        return True

    with concurrent.futures.ThreadPoolExecutor(max_workers=16) as pool:
        assert all(pool.map(worker, range(16)))


def test_package_reexports_service_and_stopped() -> None:
    import leangage

    assert hasattr(leangage, "Service")
    assert hasattr(leangage, "service")
    assert hasattr(leangage, "Stopped")
    assert issubclass(leangage.Stopped, leangage.EngineError)
