package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/updates"
)

// latestUpdates is how many updates the API lists.
const latestUpdates = 20

// The window's days, as the API names them, Monday first, as the record
// counts them.
var weekdays = []UpdateWindowDays{Monday, Tuesday, Wednesday, Thursday, Friday, Saturday, Sunday}

func windowOut(w updates.Window) UpdateWindow {
	out := UpdateWindow{Days: []UpdateWindowDays{}, StartHour: w.StartHour}
	for i, day := range weekdays {
		if w.Days&(1<<i) != 0 {
			out.Days = append(out.Days, day)
		}
	}
	return out
}

func windowIn(in UpdateWindow) updates.Window {
	w := updates.Window{StartHour: in.StartHour}
	for i, day := range weekdays {
		for _, d := range in.Days {
			if d == day {
				w.Days |= 1 << i
			}
		}
	}
	return w
}

// updatesState answers with the state of updates, the window and the latest.
func (s *Server) updatesState(ctx context.Context, st updates.State) (Updates, error) {
	w, err := s.Updates.Window(ctx)
	if err != nil {
		return Updates{}, err
	}
	entries, err := s.Updates.Recent(ctx, latestUpdates)
	if err != nil {
		return Updates{}, err
	}
	out := Updates{Installed: st.Installed, Updating: st.Updating, Window: windowOut(w), Updates: make([]Update, len(entries))}
	if st.Newest != "" {
		out.Newest = &st.Newest
	}
	if st.Kind != "" {
		kind := UpdatesKind(st.Kind)
		out.Kind = &kind
	}
	if !st.CheckedAt.IsZero() {
		out.CheckedAt = &st.CheckedAt
	}
	if st.Refused != "" {
		out.Refused = &st.Refused
	}
	if st.Unreachable != "" {
		out.Unreachable = &st.Unreachable
	}
	for i, e := range entries {
		u := Update{At: e.At, From: e.From, To: e.To, Kind: UpdateKind(e.Kind), Outcome: UpdateOutcome(e.Outcome)}
		if e.StartedBy != "" {
			u.StartedBy = &e.StartedBy
		}
		if e.Reason != "" {
			u.Reason = &e.Reason
		}
		out.Updates[i] = u
	}
	return out, nil
}

// GetUpdates describes the state of updates.
func (s *Server) GetUpdates(ctx context.Context, _ GetUpdatesRequestObject) (GetUpdatesResponseObject, error) {
	out, err := s.updatesState(ctx, s.Updates.State())
	if err != nil {
		return nil, err
	}
	return GetUpdates200JSONResponse(out), nil
}

// CheckUpdates checks for updates now; a fix starts at once within the
// window.
func (s *Server) CheckUpdates(ctx context.Context, _ CheckUpdatesRequestObject) (CheckUpdatesResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins check for updates"))
	}
	st, err := s.Updates.Check(ctx, s.Background)
	if err != nil {
		return nil, fail(http.StatusConflict, err)
	}
	st.Updating = s.Updates.State().Updating
	out, err := s.updatesState(ctx, st)
	if err != nil {
		return nil, err
	}
	return CheckUpdates200JSONResponse(out), nil
}

// PreviewUpdateWindow previews the plain change that sets the window.
func (s *Server) PreviewUpdateWindow(ctx context.Context, req PreviewUpdateWindowRequestObject) (PreviewUpdateWindowResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins set the update window"))
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the window"))
	}
	params, err := s.Updates.SetWindowParametersFor(ctx, windowIn(*req.Body))
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	p, err := s.preview(ctx, updates.SetWindowKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewUpdateWindow201JSONResponse{p}, nil
}

// ApplyUpdate installs the newest version now, at an admin's request.
func (s *Server) ApplyUpdate(ctx context.Context, req ApplyUpdateRequestObject) (ApplyUpdateResponseObject, error) {
	who := session(ctx)
	if who.Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins apply updates"))
	}
	if req.Body == nil || req.Body.Version == "" {
		return nil, fail(http.StatusBadRequest, errors.New("name the version to apply"))
	}
	if err := s.Updates.Apply(ctx, s.Background, who.PersonID, req.Body.Version); err != nil {
		return nil, fail(http.StatusConflict, err)
	}
	return ApplyUpdate202Response{}, nil
}
