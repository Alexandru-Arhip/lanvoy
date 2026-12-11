package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

func thingRef(r *model.Ref) *ThingRef {
	if r == nil {
		return nil
	}
	out := &ThingRef{Name: r.Name}
	if r.Thing != "" {
		out.Thing = &r.Thing
	}
	return out
}

func nonNilTexts(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// GetLayer lists a layer of the model, grouped.
func (s *Server) GetLayer(ctx context.Context, req GetLayerRequestObject) (GetLayerResponseObject, error) {
	if !slices.Contains(model.Layers, string(req.Layer)) {
		return nil, fail(http.StatusNotFound, fmt.Errorf("no layer %q", req.Layer))
	}
	groups, err := s.Model.Layer(ctx, string(req.Layer))
	if err != nil {
		return nil, err
	}
	out := make(GetLayer200JSONResponse, len(groups))
	for i, g := range groups {
		out[i] = LayerGroup{Thing: optionalText(g.Thing), Name: g.Name, Rows: make([]LayerRow, len(g.Rows))}
		for j, r := range g.Rows {
			out[i].Rows[j] = LayerRow{
				Thing: optionalText(r.Thing), Name: r.Name, Kind: r.Kind, State: r.State, Level: ThingLevel(r.Level),
				On: thingRef(r.On), Details: nonNilTexts(r.Details), Noted: r.Noted,
			}
		}
	}
	return out, nil
}

// GetTrace traces a thing through the model.
func (s *Server) GetTrace(ctx context.Context, req GetTraceRequestObject) (GetTraceResponseObject, error) {
	if _, err := model.ParseThing(req.Params.Thing); err != nil {
		return nil, fail(http.StatusBadRequest, err)
	}
	tr, err := s.Model.Trace(ctx, req.Params.Thing)
	if errors.Is(err, model.ErrNoThing) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	out := GetTrace200JSONResponse{Thing: *thingRef(&tr.Thing), Tiers: make([]TraceTier, len(tr.Tiers))}
	for i, t := range tr.Tiers {
		out.Tiers[i] = TraceTier{Name: t.Name, This: t.This, Boxes: make([]TraceBox, len(t.Boxes))}
		for j, b := range t.Boxes {
			out.Tiers[i].Boxes[j] = TraceBox{Thing: optionalText(b.Thing), Name: b.Name, Kind: b.Kind, State: b.State,
				Level: ThingLevel(b.Level), Details: nonNilTexts(b.Details), Noted: b.Noted}
		}
	}
	return out, nil
}

// Search searches the model and the history.
func (s *Server) Search(ctx context.Context, req SearchRequestObject) (SearchResponseObject, error) {
	found, err := s.Model.Search(ctx, req.Params.Q)
	if err != nil {
		return nil, err
	}
	out := Search200JSONResponse{Groups: make([]SearchGroup, len(found.Groups)), History: make([]Entry, len(found.History))}
	for i, g := range found.Groups {
		out.Groups[i] = SearchGroup{Name: g.Name, Results: make([]SearchResult, len(g.Results))}
		for j, r := range g.Results {
			out.Groups[i].Results[j] = SearchResult{Thing: r.Thing, Name: r.Name, Kind: r.Kind, Detail: optionalText(r.Detail)}
		}
	}
	for i, e := range found.History {
		out.History[i] = entryOf(e)
	}
	return out, nil
}
