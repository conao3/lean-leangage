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

// Service runs the generated decision with its response, using Calculator's storage codec.
type Service struct{ Calculator }

type servedReply = leanfran.Pair[kernel.Reply, httpformat.Response]
type serviceKernel = leangage.Kernel[kernel.Principal, Snapshot, kernel.Command, WriteSet, servedReply, httpformat.Response]

func (Service) Scoped(region *leanfran.Region, run func(serviceKernel)) {
	region.WithValues(func(scope *leanfran.ValueScope) {
		run(Service{Calculator{scope}})
	})
}

func (s Service) Transition(
	actor kernel.Principal, snap Snapshot, cmd kernel.Command,
) (WriteSet, servedReply, *httpformat.Response) {
	values := service.Value.In(s.scope)
	who := values.NewPrincipal(actor)
	what := must(values.NewCommand(cmd))
	ws, reply, err := service.Handle.In(s.scope).Run(who.Take(), snap.Borrow(), what.Take())
	if refusal, ok := errors.AsType[*leanfran.ExceptError[httpformat.Response]](err); ok {
		return WriteSet{}, servedReply{}, &refusal.Value
	}
	if err != nil {
		panic(err)
	}
	defer reply.CloseIn(s.scope)
	return ws, values.ReadPairReplyResponse(reply), nil
}

func (Service) LoadTransition(
	region *leanfran.Region, actor kernel.Principal, rows [][][]sql.Val, cmd kernel.Command,
) (Snapshot, WriteSet, servedReply, *httpformat.Response, bool) {
	loaded := must(service.LoadRun(actor, rows, cmd))
	if loaded == nil {
		return Snapshot{}, WriteSet{}, servedReply{}, nil, false
	}
	var snap Snapshot
	var ws WriteSet
	region.WithValues(func(scope *leanfran.ValueScope) {
		snap = must(kernel.Value.In(scope).NewSnapshot(loaded.Fst))
		if loaded.Snd.Error == nil {
			ws = service.Value.In(scope).NewOptionMemory(loaded.Snd.Ok.Fst)
		}
	})
	return snap, ws, loaded.Snd.Ok.Snd, loaded.Snd.Error, true
}

func (s Service) EncodeStoredReply(reply servedReply) []byte {
	return s.Calculator.EncodeStoredReply(reply.Fst)
}

func (s Service) DecodeStoredReply(stored []byte) (servedReply, bool) {
	reply, ok := s.Calculator.DecodeStoredReply(stored)
	if !ok {
		return servedReply{}, false
	}
	return servedReply{Fst: reply, Snd: s.Calculator.Respond(reply, nil)}, true
}

func (Service) Respond(reply servedReply, refusal *httpformat.Response) httpformat.Response {
	if refusal != nil {
		return *refusal
	}
	return reply.Snd
}
