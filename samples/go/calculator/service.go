package calculator

import (
	"errors"

	"github.com/conao3/leanfran-go"

	"github.com/conao3/lean-leangage/langs/go/leangage"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/httpformat"
	"github.com/conao3/lean-leangage/langs/go/leangage/gen/sql"
	"github.com/conao3/lean-leangage/samples/go/calculator/gen/kernel"
	"github.com/conao3/lean-leangage/samples/go/calculator/gen/service"
)

// Service is the calculator as an engine and [leangage.RpcHandler] take it.
type Service = leangage.Service[kernel.Principal, Snapshot, kernel.Command, WriteSet, kernel.Reply, kernel.Error]

func NewService() Service {
	return leangage.NewService(Calculator{})
}

type served = leangage.Served[kernel.Reply]

// Run is service.Run.
func (c Calculator) Run(
	actor kernel.Principal, snap Snapshot, cmd kernel.Command,
) (WriteSet, served, *httpformat.Response) {
	values := service.Value.In(c.scope)
	who := values.NewPrincipal(actor)
	what := must(values.NewCommand(cmd))
	ws, reply, err := service.Handle.In(c.scope).Run(who.Take(), snap.Borrow(), what.Take())
	if refusal, ok := errors.AsType[*leanfran.ExceptError[httpformat.Response]](err); ok {
		return WriteSet{}, served{}, &refusal.Value
	}
	if err != nil {
		panic(err)
	}
	defer reply.CloseIn(c.scope)
	read := values.ReadPairReplyResponse(reply)
	return ws, served{Reply: read.Fst, Response: read.Snd}, nil
}

// LoadRun is service.LoadRun.
func (Calculator) LoadRun(
	region *leanfran.Region, actor kernel.Principal, rows [][][]sql.Val, cmd kernel.Command,
) (Snapshot, WriteSet, served, *httpformat.Response, bool) {
	loaded := must(service.LoadRun(actor, rows, cmd))
	if loaded == nil {
		return Snapshot{}, WriteSet{}, served{}, nil, false
	}
	var snap Snapshot
	var ws WriteSet
	region.WithValues(func(scope *leanfran.ValueScope) {
		snap = must(kernel.Value.In(scope).NewSnapshot(loaded.Fst))
		if loaded.Snd.Error == nil {
			ws = service.Value.In(scope).NewOptionMemory(loaded.Snd.Ok.Fst)
		}
	})
	reply := loaded.Snd.Ok.Snd
	return snap, ws, served{Reply: reply.Fst, Response: reply.Snd}, loaded.Snd.Error, true
}
