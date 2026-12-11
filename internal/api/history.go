package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
)

// ListHistory returns a page of the history, newest first.
func (s *Server) ListHistory(ctx context.Context, req ListHistoryRequestObject) (ListHistoryResponseObject, error) {
	p := req.Params
	f := history.Filter{}
	if p.Thing != nil {
		kind, id, _ := strings.Cut(*p.Thing, ":")
		n, err := strconv.ParseInt(id, 10, 64)
		switch {
		case err != nil || n <= 0:
			return nil, fail(http.StatusBadRequest, errors.New("a thing is machine:6, cluster:2, kubernetes:1 or asset:4"))
		case kind != history.MachineThing && kind != history.ClusterThing && kind != history.KubernetesThing && kind != history.AssetThing:
			return nil, fail(http.StatusBadRequest, errors.New("the history filters by a machine, a cluster, a Kubernetes cluster or an asset"))
		}
		f.Thing = history.Thing{Kind: kind, ID: n}
	}
	if p.Kind != nil {
		for _, k := range *p.Kind {
			f.Kinds = append(f.Kinds, string(k))
		}
	}
	if p.Person != nil {
		f.Person = *p.Person
	}
	if p.From != nil {
		f.From = *p.From
	}
	if p.To != nil {
		f.To = *p.To
	}
	if p.Limit != nil {
		f.Limit = *p.Limit
	}
	if p.Offset != nil {
		f.Offset = *p.Offset
	}
	entries, err := history.List(ctx, s.DB, f)
	if err != nil {
		return nil, err
	}
	out := make(ListHistory200JSONResponse, len(entries))
	for i, e := range entries {
		out[i] = entryOf(e)
	}
	return out, nil
}

// entryOf gives a history entry as the API shows it.
func entryOf(e history.Entry) Entry {
	out := Entry{At: e.At, Kind: EntryKind(e.Kind), Who: e.Who(), Summary: e.Summary}
	if e.PersonID != 0 {
		out.Person = &e.PersonID
	}
	if e.AboutPersonID != 0 {
		out.About = &Person{Id: e.AboutPersonID, Name: e.AboutPersonName}
	}
	if e.MachineID != 0 {
		out.Machine = &e.MachineID
		out.MachineName = &e.MachineName
	}
	if e.ChangeID != 0 {
		out.Change = &e.ChangeID
	}
	if e.NoteVersion != 0 {
		out.NoteVersion = &e.NoteVersion
	}
	return out
}
