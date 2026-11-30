package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// GetChange returns a change's report.
func (s *Server) GetChange(ctx context.Context, req GetChangeRequestObject) (GetChangeResponseObject, error) {
	r, err := s.Engine.Report(ctx, req.Change)
	if err != nil {
		if mapped, ok := changeError(err); ok {
			return nil, mapped
		}
		return nil, err
	}
	report, err := s.report(ctx, r)
	if err != nil {
		return nil, err
	}
	return GetChange200JSONResponse(report), nil
}

// ApproveChange records the signed-in admin's approval.
func (s *Server) ApproveChange(ctx context.Context, req ApproveChangeRequestObject) (ApproveChangeResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the code"))
	}
	reason := ""
	if req.Body.Reason != nil {
		reason = *req.Body.Reason
	}
	if err := s.Engine.Approve(ctx, req.Change, session(ctx).PersonID, req.Body.Code, reason); err != nil {
		if mapped, ok := changeError(err); ok {
			return nil, mapped
		}
		return nil, err
	}
	return ApproveChange204Response{}, nil
}

// StartChange checks a change and locks its targets, then runs its steps in
// the background.
func (s *Server) StartChange(ctx context.Context, req StartChangeRequestObject) (StartChangeResponseObject, error) {
	execution, err := s.Engine.Begin(ctx, req.Change, session(ctx).PersonID)
	if err != nil {
		return nil, startError(err)
	}
	s.execute(execution)
	return StartChange202Response{}, nil
}

// RetryChange runs a failed or interrupted change again, in the background.
func (s *Server) RetryChange(ctx context.Context, req RetryChangeRequestObject) (RetryChangeResponseObject, error) {
	execution, err := s.Engine.BeginRetry(ctx, req.Change, session(ctx).PersonID)
	if err != nil {
		return nil, startError(err)
	}
	s.execute(execution)
	return RetryChange202Response{}, nil
}

// PreviewUndo previews the change that undoes another.
func (s *Server) PreviewUndo(ctx context.Context, req PreviewUndoRequestObject) (PreviewUndoResponseObject, error) {
	p, err := s.Engine.Undo(ctx, req.Change, session(ctx).PersonID)
	if err != nil {
		return nil, previewError(err)
	}
	return PreviewUndo201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// execute runs a begun change's steps past the request, until Background
// ends; events tell its progress.
func (s *Server) execute(execution *changes.Execution) {
	s.running.Go(func() {
		if _, err := execution.Execute(s.Background); err != nil {
			slog.Error("running a change", "change", execution.ChangeID(), "error", err)
		}
	})
}

// report turns the engine's report into the API's, with people named.
func (s *Server) report(ctx context.Context, r changes.Report) (Report, error) {
	ids := []int64{r.RequestedBy}
	if r.Approval != nil {
		ids = append(ids, r.Approval.ApprovedBy)
	}
	for _, run := range r.Runs {
		ids = append(ids, run.StartedBy)
	}
	names, err := s.names(ctx, ids)
	if err != nil {
		return Report{}, err
	}
	person := func(id int64) Person { return Person{Id: id, Name: names[id]} }

	out := Report{
		Change: r.ChangeID, RequestedBy: person(r.RequestedBy), State: ReportState(r.State),
		Undoes: r.Undoes, ApprovalReasons: nonNil(r.ApprovalReasons),
		Runs: make([]ChangeRun, len(r.Runs)), Steps: make([]StepReport, len(r.Steps)),
	}
	if a := r.Approval; a != nil {
		out.Approval = &Approval{ApprovedBy: person(a.ApprovedBy), ApprovedAt: a.ApprovedAt, SelfApproval: a.SelfApproval, Reason: a.Reason}
	}
	for i, run := range r.Runs {
		out.Runs[i] = ChangeRun{Attempt: run.Attempt, StartedBy: person(run.StartedBy), StartedAt: run.StartedAt}
	}
	for i, step := range r.Steps {
		p := plannedStep(step.PlannedStep)
		out.Steps[i] = StepReport{
			Position: p.Position, Name: p.Name, Stops: p.Stops, Destroys: p.Destroys, Undoable: p.Undoable, Reverts: p.Reverts,
			Result: StepReportResult(step.Result), Reason: step.Reason,
		}
		if step.Progress != "" {
			out.Steps[i].Progress = &step.Progress
		}
	}
	return out, nil
}

// names looks people's names up, so a replaced name shows its label.
func (s *Server) names(ctx context.Context, ids []int64) (map[int64]string, error) {
	rows, err := s.DB.Query(ctx, "SELECT id, name FROM accounts.people WHERE id = ANY($1)", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}
