package api

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
)

// ListHistory returns a page of the history, newest first.
func (s *Server) ListHistory(ctx context.Context, req ListHistoryRequestObject) (ListHistoryResponseObject, error) {
	p := req.Params
	f := history.Filter{}
	if p.Machine != nil {
		f.Machine = *p.Machine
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
		out[i] = Entry{At: e.At, Kind: EntryKind(e.Kind), Who: e.Who(), Summary: e.Summary}
		if e.PersonID != 0 {
			out[i].Person = &e.PersonID
		}
		if e.AboutPersonID != 0 {
			out[i].About = &Person{Id: e.AboutPersonID, Name: e.AboutPersonName}
		}
		if e.MachineID != 0 {
			out[i].Machine = &e.MachineID
			out[i].MachineName = &e.MachineName
		}
		if e.ChangeID != 0 {
			out[i].Change = &e.ChangeID
		}
	}
	return out, nil
}
