"""Generated `Notes.Store` row codecs and PostgreSQL round-trip tests in Python."""

import os
import subprocess

from leangage import MemoryEngine, Refused
from leangage.gen import sql
from leangage.pg import Config, PgEngine
from leangage.pg.testing import cluster
from leangage_notes import KERNEL, STORAGE, refusal_name
from leangage_notes.gen import kernel, store
from test_notes_differential import COMMANDS, parse, show


def test_notes_store_row_functions_and_writes() -> None:
    members = [
        kernel.Member(user=1, admin=True),
        kernel.Member(user=2**63, admin=False),
        kernel.Member(user=2**64 - 1, admin=True),
    ]
    notes = [
        kernel.Note(id=1, owner=1, shared=False, body="secret"),
        kernel.Note(id=2**63, owner=2**64 - 1, shared=True, body="shared note"),
    ]
    member_rows = [store.memberRow(m) for m in members]
    note_rows = [store.noteRow(n) for n in notes]
    for m, row in zip(members, member_rows, strict=True):
        assert store.memberOfRow(row) == m
    for n, row in zip(notes, note_rows, strict=True):
        assert store.noteOfRow(row) == n

    loaded = store.load([member_rows, note_rows])
    assert loaded == kernel.Snapshot(members=members, notes=notes)
    assert store.load([member_rows]) is None
    assert store.load([[[sql.Val_text(v="bad")]], []]) is None

    ws = [
        kernel.Write_putMember(m=members[0]),
        kernel.Write_putNote(n=notes[0]),
        kernel.Write_delNote(id=1),
        kernel.Write_delMember(user=1),
    ]
    compiled = store.writes(ws)
    assert len(compiled) == 4


def test_notes_postgres_engine_agrees_with_memory_and_lean() -> None:
    lines = COMMANDS.read_text(encoding="utf-8").splitlines()[:600]
    lean = subprocess.run(
        [os.environ["LEANGAGE_NOTES_ORACLE"]],
        input="\n".join(lines) + "\n",
        capture_output=True,
        text=True,
        check=True,
    ).stdout.splitlines()

    memory = MemoryEngine(KERNEL)
    mem_out = []
    for text in lines:
        actor, cmd = parse(text)
        try:
            mem_out.append(f"ok {show(memory.execute(actor, cmd))}")
        except Refused as e:
            mem_out.append(f"error {refusal_name(e.error)}")
    assert mem_out == lean

    for name, cache in [("py_notes_pg_uncached", 0), ("py_notes_pg_cached", 1024)]:
        url = cluster().locked(STORAGE, name)
        pg = PgEngine.connect(STORAGE, url, 2, Config(cache_tenants=cache))
        try:
            pg_out = []
            for text in lines:
                actor, cmd = parse(text)
                try:
                    pg_out.append(f"ok {show(pg.execute(actor, cmd))}")
                except Refused as e:
                    pg_out.append(f"error {refusal_name(e.error)}")
            assert pg_out == lean, f"cache={cache}"

            admin = kernel.Principal(org=99, user=1)
            add_admin = kernel.Command_addMember(user=1, admin=True)
            put = kernel.Command_putNote(id=7, body="persisted", shared=False)
            assert (
                show(pg.execute_idempotent(admin, "u1", "k1", b"add", add_admin))
                == "done"
            )
            assert show(pg.execute_idempotent(admin, "u1", "k2", b"put", put)) == "done"
            list_cmd = kernel.Command_listNotes()
            first = pg.execute_idempotent(admin, "u1", "k3", b"list", list_cmd)
            pg.execute(admin, kernel.Command_deleteNote(id=7))
            replayed = pg.execute_idempotent(admin, "u1", "k3", b"list", list_cmd)
            assert show(replayed) == show(first) == "notes 1 7:1:0:persisted"
        finally:
            pg.close()
