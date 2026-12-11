import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
PACKAGES = ["langs/rust/leangage", "langs/rust/leangage-pg", "langs/python"]
FILES = ["LICENSE", "NOTICE"]


def test_packages_hold_license_and_notice() -> None:
    for package in PACKAGES:
        for name in FILES:
            path = ROOT / package / name
            assert path.read_bytes() == (ROOT / name).read_bytes(), path


def test_crates_include_license_and_notice() -> None:
    for package in PACKAGES[:2]:
        manifest = tomllib.loads((ROOT / package / "Cargo.toml").read_text())
        assert set(FILES) <= set(manifest["package"]["include"]), package


def test_wheel_names_license_and_notice() -> None:
    project = tomllib.loads((ROOT / "langs/python/pyproject.toml").read_text())
    assert project["project"]["license-files"] == FILES
