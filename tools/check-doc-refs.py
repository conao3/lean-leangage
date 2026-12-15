"""Check that documentation references to Lean theorems, axioms, files, anchors, and tests resolve.

Reads Markdown, Lean, Rust, Python, and Go source files directly without running a build.
"""

from __future__ import annotations

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

LEAN_ROOTS = ("langs/lean", "samples/lean")

# Wire-level JSON command/error strings mentioned in docs/proofs.md that are not Lean theorems.
WIRE_STRINGS = frozenset(
    {
        "division_by_zero",
        "put_note",
        "not_found",
        "bad_text",
        "add_member",
        "remove_member",
        "delete_note",
        "read_note",
        "list_notes",
        "list_members",
    }
)

DECL_RE = re.compile(
    r"^(?:private\s+|protected\s+|noncomputable\s+|partial\s+|unsafe\s+|@\[[^\]]+\]\s*)*"
    r"(theorem|lemma|def|abbrev|structure|inductive|class|opaque|axiom)\s+([A-Za-z_][\w'.]*)"
)
NS_RE = re.compile(r"^namespace\s+([A-Za-z_][\w'.]*)")
END_RE = re.compile(r"^end(?:\s+([A-Za-z_][\w'.]*))?\s*$")
LINK_RE = re.compile(r"(?<!!)\[[^\]]+\]\(([^)]+)\)")
PATH_RE = re.compile(
    r"`((?:langs|samples|audit|docs|tools|bench|testdata)/[^`\s<>*?]+)`"
)
QUAL_LEAN_RE = re.compile(r"`((?:Leangage|Calculator|Notes)\.[A-Za-z_][\w.]*)`")
SNAKE_RE = re.compile(r"^[A-Za-z][A-Za-z0-9]*_[A-Za-z0-9_]+$")


def module_name(path: Path) -> str:
    rel = path.relative_to(ROOT)
    if rel.parts[:2] in (("langs", "lean"), ("samples", "lean")):
        return ".".join(rel.parts[2:]).removesuffix(".lean")
    raise ValueError(f"unexpected Lean path: {rel}")


def is_oracle_module(mod: str) -> bool:
    return mod.startswith("Oracle.") or mod.endswith("Oracle")


def github_slug(heading: str) -> str:
    s = heading.strip()
    s = re.sub(r"`([^`]*)`", r"\1", s)
    s = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", s)
    s = s.lower()
    s = re.sub(r"[^\w\s-]", "", s)
    s = re.sub(r"\s", "-", s)
    return s


def heading_slugs(path: Path) -> set[str]:
    slugs: set[str] = set()
    counts: dict[str, int] = {}
    in_fence = False
    for line in path.read_text(encoding="utf-8").splitlines():
        if re.match(r"^\s*```", line):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        hm = re.match(r"^#{1,6}\s+(.+?)\s*#*\s*$", line)
        if hm:
            base = github_slug(hm.group(1))
            n = counts.get(base, 0)
            counts[base] = n + 1
            slugs.add(base if n == 0 else f"{base}-{n}")
        for am in re.finditer(r'<a\s+(?:id|name)=["\']([^"\']+)["\']', line):
            slugs.add(am.group(1))
    return slugs


def index_lean(
    root: Path,
) -> tuple[
    set[str],
    dict[str, set[str]],
    dict[str, set[tuple[str, str]]],
    dict[str, set[tuple[str, str]]],
]:
    all_mods: set[str] = set()
    thms_by_mod: dict[str, set[str]] = {}
    decls_by_name: dict[str, set[tuple[str, str]]] = {}
    decls_by_qual: dict[str, set[tuple[str, str]]] = {}

    lean_files = sorted(
        p
        for base in LEAN_ROOTS
        for p in (root / base).rglob("*.lean")
        if ".lake" not in p.parts
    )
    for path in lean_files:
        mod = module_name(path)
        all_mods.add(mod)
        ns_stack: list[str] = []
        for line in path.read_text(encoding="utf-8").splitlines():
            nm = NS_RE.match(line)
            if nm:
                ns_stack.extend(nm.group(1).split("."))
                continue
            em = END_RE.match(line)
            if em and em.group(1):
                for _ in em.group(1).split("."):
                    if ns_stack:
                        ns_stack.pop()
                continue
            dm = DECL_RE.match(line)
            if not dm:
                continue
            kind, name = dm.group(1), dm.group(2)
            full = ".".join([*ns_stack, name]) if ns_stack else name
            short = name.split(".")[-1]
            entry = (mod, kind)
            decls_by_name.setdefault(short, set()).add(entry)
            decls_by_name.setdefault(name, set()).add(entry)
            decls_by_qual.setdefault(full, set()).add(entry)
            parts = full.split(".")
            for i in range(len(parts)):
                decls_by_qual.setdefault(".".join(parts[i:]), set()).add(entry)
            if kind in ("theorem", "lemma"):
                thms_by_mod.setdefault(mod, set()).add(full)
    return all_mods, thms_by_mod, decls_by_name, decls_by_qual


def read_axiom_modules(root: Path) -> set[str]:
    text = (root / "audit/Audit/Axioms.lean").read_text(encoding="utf-8")
    m = re.search(r"^#assert_standard_axioms\s+(.*)", text, re.MULTILINE | re.DOTALL)
    if not m:
        raise RuntimeError("audit/Audit/Axioms.lean: missing #assert_standard_axioms")
    return set(m.group(1).split())


def main() -> int:
    problems: list[str] = []
    counts = {
        "axiom_mods": 0,
        "links": 0,
        "paths": 0,
        "qual_lean": 0,
        "theorems": 0,
        "contract_tests": 0,
    }

    all_mods, thms_by_mod, decls_by_name, decls_by_qual = index_lean(ROOT)
    axiom_mods = read_axiom_modules(ROOT)
    counts["axiom_mods"] = len(axiom_mods)

    # 1. Every Lean module with theorems (outside oracles) must be covered by Audit/Axioms.lean.
    expected_axiom_mods = {m for m in thms_by_mod if not is_oracle_module(m)}
    for mod in sorted(expected_axiom_mods - axiom_mods):
        problems.append(
            f"audit/Audit/Axioms.lean: module {mod} defines theorems but is missing from #assert_standard_axioms"
        )
    for mod in sorted(axiom_mods - expected_axiom_mods):
        problems.append(
            f"audit/Audit/Axioms.lean: module {mod} in #assert_standard_axioms has no theorems"
        )

    # 2. Check Markdown links, heading anchors, and backticked repo paths.
    md_files = [
        ROOT / "README.md",
        ROOT / "AGENTS.md",
        *sorted((ROOT / "docs").glob("*.md")),
    ]
    slug_cache: dict[Path, set[str]] = {}

    def slugs_for(path: Path) -> set[str]:
        if path not in slug_cache:
            slug_cache[path] = heading_slugs(path)
        return slug_cache[path]

    for path in md_files:
        rel = path.relative_to(ROOT)
        in_fence = False
        for lineno, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
            if re.match(r"^\s*```", line):
                in_fence = not in_fence
                continue
            if in_fence:
                continue
            for lm in LINK_RE.finditer(line):
                raw = lm.group(1).strip()
                if raw.startswith(("http://", "https://", "mailto:")):
                    continue
                counts["links"] += 1
                target, _, frag = raw.partition("#")
                tpath = path if not target else (path.parent / target).resolve()
                if not tpath.exists():
                    problems.append(f"{rel}:{lineno}: broken link target {raw!r}")
                elif (
                    frag
                    and tpath.is_file()
                    and tpath.suffix == ".md"
                    and frag not in slugs_for(tpath)
                ):
                    problems.append(
                        f"{rel}:{lineno}: missing anchor #{frag} in {tpath.relative_to(ROOT)}"
                    )
            for pm in PATH_RE.finditer(line):
                target_rel = pm.group(1).rstrip(".,:;")
                counts["paths"] += 1
                if not (ROOT / target_rel).exists():
                    problems.append(f"{rel}:{lineno}: missing repo path `{target_rel}`")

    # 3. Qualified Lean references in README.md and docs/*.md.
    doc_files = [ROOT / "README.md", *sorted((ROOT / "docs").glob("*.md"))]
    for path in doc_files:
        rel = path.relative_to(ROOT)
        in_fence = False
        for lineno, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
            if re.match(r"^\s*```", line):
                in_fence = not in_fence
                continue
            if in_fence:
                continue
            for qm in QUAL_LEAN_RE.finditer(line):
                ref = qm.group(1)
                counts["qual_lean"] += 1
                if ref not in all_mods and ref not in decls_by_qual:
                    problems.append(f"{rel}:{lineno}: unknown Lean reference `{ref}`")

    def check_theorem_ref(where: str, name: str) -> None:
        counts["theorems"] += 1
        entries = decls_by_name.get(name, set()) | decls_by_qual.get(name, set())
        thm_entries = [
            (mod, kind) for mod, kind in entries if kind in ("theorem", "lemma")
        ]
        if not thm_entries:
            problems.append(f"{where}: `{name}` does not name a Lean theorem or lemma")
            return
        if not any(mod in axiom_mods for mod, _ in thm_entries):
            mods = ", ".join(sorted({mod for mod, _ in thm_entries}))
            problems.append(
                f"{where}: theorem `{name}` (in {mods}) is not covered by Audit/Axioms.lean"
            )

    # 4. Theorem / Property tables in docs/*.md.
    for path in sorted((ROOT / "docs").glob("*.md")):
        rel = path.relative_to(ROOT)
        in_table = False
        for lineno, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
            if re.match(r"^\|\s*(?:Theorem|Property)\s*\|", line):
                in_table = True
                continue
            if in_table:
                if not line.startswith("|"):
                    in_table = False
                    continue
                if re.match(r"^\|\s*-+", line):
                    continue
                first_cell = line.split("|")[1]
                for name in re.findall(r"`([^`]+)`", first_cell):
                    check_theorem_ref(f"{rel}:{lineno}", name)

    # 5. Theorem citations in docs/proofs.md (## Proved section).
    proofs_path = ROOT / "docs/proofs.md"
    proofs_lines = proofs_path.read_text(encoding="utf-8").splitlines()
    in_proved = False
    in_fence = False
    for lineno, line in enumerate(proofs_lines, 1):
        if line.startswith("## Proved"):
            in_proved = True
            continue
        if in_proved and line.startswith("## "):
            break
        if not in_proved:
            continue
        if re.match(r"^\s*```", line):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        for span in re.findall(r"`([^`]+)`", line):
            if SNAKE_RE.match(span) and span not in WIRE_STRINGS:
                check_theorem_ref(f"docs/proofs.md:{lineno}", span)

    # 6. PostgreSQL contract test table in docs/proofs.md across Rust, Python, and Go.
    rs_tests = set(
        re.findall(
            r"\bfn\s+([a-z0-9_]+)\s*\(",
            (ROOT / "langs/rust/leangage-pg/tests/contract.rs").read_text(
                encoding="utf-8"
            ),
        )
    )
    py_tests = set(
        re.findall(
            r"\bdef\s+(test_[a-z0-9_]+)\s*\(",
            (ROOT / "langs/python/test/test_pg_contract.py").read_text(
                encoding="utf-8"
            ),
        )
    )
    go_tests = set(
        re.findall(
            r"\bfunc\s+(Test[A-Za-z0-9_]+)\s*\(",
            (ROOT / "langs/go/leangage/pg/contract_test.go").read_text(
                encoding="utf-8"
            ),
        )
    )

    in_contract = False
    for lineno, line in enumerate(proofs_lines, 1):
        if line.startswith("  | Item of the contract |"):
            in_contract = True
            continue
        if in_contract:
            if not line.lstrip().startswith("|"):
                break
            if re.match(r"^\s*\|\s*-+", line):
                continue
            tests_cell = line.split("|")[2]
            for name in re.findall(r"`([a-z][a-z0-9_]+)`", tests_cell):
                if "_" not in name:
                    continue
                counts["contract_tests"] += 1
                camel = "Test" + "".join(w.capitalize() for w in name.split("_"))
                if name not in rs_tests:
                    problems.append(
                        f"docs/proofs.md:{lineno}: missing Rust contract test `{name}`"
                    )
                if f"test_{name}" not in py_tests:
                    problems.append(
                        f"docs/proofs.md:{lineno}: missing Python contract test `test_{name}`"
                    )
                if camel not in go_tests:
                    problems.append(
                        f"docs/proofs.md:{lineno}: missing Go contract test `{camel}`"
                    )

    for key, val in counts.items():
        if val == 0:
            problems.append(f"check-doc-refs: checked 0 entries for {key}")

    for problem in problems:
        print(problem, file=sys.stderr)
    if problems:
        return 1

    print(
        f"{counts['axiom_mods']} axiom modules, {counts['theorems']} theorem refs, "
        f"{counts['qual_lean']} qualified Lean refs, {counts['contract_tests']} contract tests (x3), "
        f"{counts['links']} links and {counts['paths']} repo paths resolved"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
