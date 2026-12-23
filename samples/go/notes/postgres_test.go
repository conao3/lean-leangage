package notes

import (
	"bytes"
	"math"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/sql"
	"github.com/conao3/lean-leangage/langs/go/leangage/pg"
	"github.com/conao3/lean-leangage/langs/go/leangage/pg/pgtest"
	"github.com/conao3/lean-leangage/samples/go/notes/gen/kernel"
	"github.com/conao3/lean-leangage/samples/go/notes/gen/store"
)

func TestNotesStoreRowFunctionsAndWrites(t *testing.T) {
	t.Parallel()
	members := []kernel.Member{
		{User: 1, Admin: true},
		{User: 1 << 63, Admin: false},
		{User: math.MaxUint64, Admin: true},
	}
	noteItems := []kernel.Note{
		{Id: 1, Owner: 1, Shared: false, Body: "secret"},
		{Id: 1 << 63, Owner: math.MaxUint64, Shared: true, Body: "shared note"},
	}
	var memberRows, noteRows [][]sql.Val
	for _, m := range members {
		row := store.MemberRow(m)
		got, err := store.MemberOfRow(row)
		if err != nil || got == nil || *got != m {
			t.Fatalf("MemberOfRow(%v): got %v, err %v", m, got, err)
		}
		memberRows = append(memberRows, row)
	}
	for _, n := range noteItems {
		row, err := store.NoteRow(n)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.NoteOfRow(row)
		if err != nil || got == nil || *got != n {
			t.Fatalf("NoteOfRow(%v): got %v, err %v", n, got, err)
		}
		noteRows = append(noteRows, row)
	}
	loaded, err := store.Load([][][]sql.Val{memberRows, noteRows})
	if err != nil || loaded == nil {
		t.Fatalf("Load: %v %v", loaded, err)
	}
	if !reflect.DeepEqual(loaded.Members, members) || !reflect.DeepEqual(loaded.Notes, noteItems) {
		t.Fatalf("loaded snapshot mismatch: %+v", loaded)
	}
	if bad, err := store.Load([][][]sql.Val{memberRows}); err != nil || bad != nil {
		t.Fatalf("expected nil on single-table input, got %v %v", bad, err)
	}
	writes, err := store.Writes([]kernel.Write{
		kernel.WritePutMember{M: members[0]},
		kernel.WritePutNote{N: noteItems[0]},
		kernel.WriteDelNote{Id: 1},
		kernel.WriteDelMember{User: 1},
	})
	if err != nil || len(writes) != 4 {
		t.Fatalf("Writes: %d, err %v", len(writes), err)
	}
}

func trackLeaks(t *testing.T) func() int64 {
	t.Helper()
	leanfran.TrackLeakedValues(true)
	t.Cleanup(func() { leanfran.TrackLeakedValues(false) })
	before := leanfran.LeakedValues()
	_ = kernel.Handle.Init()
	for deadline := time.Now().Add(10 * time.Second); leanfran.LeakedValues() == before; {
		if time.Now().After(deadline) {
			t.Fatal("a value dropped without Close is not counted")
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	start := leanfran.LeakedValues()
	return func() int64 {
		collect()
		return leanfran.LeakedValues() - start
	}
}

func TestNotesPostgresEngineAgreesWithMemoryAndLean(t *testing.T) {
	path, ok := os.LookupEnv("LEANGAGE_NOTES_ORACLE")
	if !ok {
		t.Fatal("LEANGAGE_NOTES_ORACLE is required")
	}
	text, err := os.ReadFile(commandList)
	if err != nil {
		t.Fatal(err)
	}
	allLines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")[:600]
	input := strings.Join(allLines, "\n") + "\n"
	oracle := exec.Command(path)
	oracle.Stdin = strings.NewReader(input)
	var outBuf bytes.Buffer
	oracle.Stdout = &outBuf
	if err := oracle.Run(); err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSuffix(outBuf.String(), "\n"), "\n")

	leaked := trackLeaks(t)
	for _, tc := range []struct {
		name  string
		cache int
	}{
		{"go_notes_pg_uncached", 0},
		{"go_notes_pg_cached", 1024},
	} {
		url := pgtest.Start(t).Locked(t, Notes{}.Tables(), tc.name)
		cfg := pg.DefaultConfig()
		cfg.CacheTenants = tc.cache
		pgEngine, err := ConnectEngine(url, 2, cfg)
		if err != nil {
			t.Fatal(err)
		}
		memEngine := NewEngine()
		for i, line := range allLines {
			actor, cmd := parse(t, line)
			reply, refusal, err := pgEngine.Execute(actor, cmd, nil)
			if err != nil {
				t.Fatalf("cache %d line %d: %v", tc.cache, i+1, err)
			}
			memReply, memRefusal, memErr := memEngine.Execute(actor, cmd, nil)
			if memErr != nil {
				t.Fatal(memErr)
			}
			var gotPg, gotMem string
			if refusal != nil {
				gotPg = "error " + RefusalName(*refusal)
			} else {
				gotPg = "ok " + show(t, reply)
			}
			if memRefusal != nil {
				gotMem = "error " + RefusalName(*memRefusal)
			} else {
				gotMem = "ok " + show(t, memReply)
			}
			if gotPg != gotMem || gotPg != want[i] {
				t.Fatalf("cache %d line %d (%s): pg=%s mem=%s lean=%s", tc.cache, i+1, line, gotPg, gotMem, want[i])
			}
		}

		admin := kernel.Principal{Org: 99, User: 1}
		if _, refusal, err := pgEngine.Execute(admin, kernel.CommandAddMember{User: 1, Admin: true}, nil); err != nil || refusal != nil {
			t.Fatalf("add admin: %v %v", refusal, err)
		}
		if _, refusal, err := pgEngine.Execute(admin, kernel.CommandPutNote{Id: 7, Body: "persisted", Shared: false}, nil); err != nil || refusal != nil {
			t.Fatalf("put note: %v %v", refusal, err)
		}
		idem := &leangage.Idempotency{Scope: "u1", Key: "list-k", Fingerprint: []byte("list")}
		first, refusal, err := pgEngine.Execute(admin, kernel.CommandListNotes{}, idem)
		if err != nil || refusal != nil {
			t.Fatalf("list notes: %v %v", refusal, err)
		}
		if _, refusal, err := pgEngine.Execute(admin, kernel.CommandDeleteNote{Id: 7}, nil); err != nil || refusal != nil {
			t.Fatalf("delete note: %v %v", refusal, err)
		}
		replayed, refusal, err := pgEngine.Execute(admin, kernel.CommandListNotes{}, idem)
		if err != nil || refusal != nil || show(t, replayed) != show(t, first) {
			t.Fatalf("replay mismatch: got %v, want %v", replayed, first)
		}

		memEngine.Close()
		pgEngine.Close()
	}
	if n := leaked(); n != 0 {
		t.Fatalf("%d values leaked", n)
	}
}
