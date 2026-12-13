package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
)

// ListPeople lists everyone with an account.
func (s *Server) ListPeople(ctx context.Context, _ ListPeopleRequestObject) (ListPeopleResponseObject, error) {
	people, err := s.Access.People(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListPeople200JSONResponse, len(people))
	for i, p := range people {
		keys, err := s.Access.Keys(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		scopes := make([]Scope, len(p.Scopes))
		for j, sc := range p.Scopes {
			scopes[j] = Scope{Machine: optionalID(sc.Machine), HostName: optionalText(sc.HostName),
				Cluster: optionalID(sc.Cluster), ClusterName: optionalText(sc.ClusterName),
				Kubernetes: optionalID(sc.Kubernetes), KubernetesName: optionalText(sc.KubernetesName), Level: ScopeLevel(sc.Level)}
		}
		out[i] = Account{Person: p.ID, Name: p.Name, Username: p.Username, Role: AccountRole(p.Role), State: AccountState(p.State), Replaced: p.Replaced,
			CreatedAt: p.CreatedAt, Scopes: scopes, Keys: sshKeys(keys)}
		if p.State == access.Disabled && !p.Replaced {
			label := access.SuggestedLabel(p)
			out[i].SuggestedLabel = &label
		}
	}
	return out, nil
}

// PreviewGiveScope previews the access change that gives a person a scope.
func (s *Server) PreviewGiveScope(ctx context.Context, req PreviewGiveScopeRequestObject) (PreviewGiveScopeResponseObject, error) {
	if err := onlyAdmins(ctx, "give scopes"); err != nil {
		return nil, err
	}
	named := 0
	if req.Body != nil {
		for _, id := range []*int64{req.Body.Machine, req.Body.Cluster, req.Body.Kubernetes} {
			if id != nil {
				named++
			}
		}
	}
	if named != 1 {
		return nil, fail(http.StatusBadRequest, errors.New("send a machine, a cluster or a Kubernetes cluster, and the level"))
	}
	if _, err := s.Access.Person(ctx, req.Person); err != nil {
		return nil, personError(err)
	}
	level := access.ScopeLevel(req.Body.Level)
	var params access.GiveScopeParameters
	var err error
	switch {
	case req.Body.Kubernetes != nil:
		params, err = s.Access.GiveKubernetesScopeParametersFor(ctx, req.Person, *req.Body.Kubernetes, level)
	case req.Body.Cluster != nil:
		params, err = s.Access.GiveClusterScopeParametersFor(ctx, req.Person, *req.Body.Cluster, level)
	default:
		params, err = s.Access.GiveScopeParametersFor(ctx, req.Person, *req.Body.Machine, level)
	}
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.GiveScopeKind, params)
	if err != nil {
		return nil, personError(err)
	}
	return PreviewGiveScope201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// PreviewRemoveScope previews the access change that removes a person's
// scope on a machine.
func (s *Server) PreviewRemoveScope(ctx context.Context, req PreviewRemoveScopeRequestObject) (PreviewRemoveScopeResponseObject, error) {
	if err := onlyAdmins(ctx, "remove scopes"); err != nil {
		return nil, err
	}
	if _, err := s.Access.Person(ctx, req.Person); err != nil {
		return nil, personError(err)
	}
	params, err := s.Access.RemoveScopeParametersFor(ctx, req.Person, req.Machine)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.RemoveScopeKind, params)
	if err != nil {
		return nil, personError(err)
	}
	return PreviewRemoveScope201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// PreviewApprovalForEveryChange previews the access change that marks a
// machine as needing approval for every change, or unmarks it.
func (s *Server) PreviewApprovalForEveryChange(ctx context.Context, req PreviewApprovalForEveryChangeRequestObject) (PreviewApprovalForEveryChangeResponseObject, error) {
	if err := onlyAdmins(ctx, "mark machines"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether every change needs approval"))
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.SetEveryChangeKind,
		access.SetEveryChangeParameters{Machine: req.Machine, Required: req.Body.Required})
	if err != nil {
		return nil, previewError(err)
	}
	return PreviewApprovalForEveryChange201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// onlyAdmins refuses an engineer what only admins may do.
func onlyAdmins(ctx context.Context, what string) error {
	if session(ctx).Role != access.Admin {
		return fail(http.StatusForbidden, fmt.Errorf("only admins %s", what))
	}
	return nil
}

// personError answers a person that does not exist with 404.
func personError(err error) error {
	if errors.Is(err, access.ErrNoPerson) {
		return fail(http.StatusNotFound, err)
	}
	if errors.Is(err, access.ErrLastAdmin) || errors.Is(err, access.ErrReplaced) {
		return fail(http.StatusConflict, err)
	}
	return previewError(err)
}

// PreviewCreateAccount previews the access change that creates an account.
func (s *Server) PreviewCreateAccount(ctx context.Context, req PreviewCreateAccountRequestObject) (PreviewCreateAccountResponseObject, error) {
	if err := onlyAdmins(ctx, "create accounts"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the name, user name and role"))
	}
	request, err := s.Access.RequestAccount(ctx, req.Body.Name, req.Body.Username, access.Role(req.Body.Role), session(ctx).PersonID)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.CreateAccountKind, access.CreateAccountParameters{
		Request: request, CreatedBy: session(ctx).PersonID,
	})
	if errors.Is(err, access.ErrUsernameTaken) {
		return nil, fail(http.StatusConflict, err)
	}
	if err != nil {
		return nil, previewError(err)
	}
	return PreviewCreateAccount201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// PreviewSetRole previews the access change that changes a person's role.
func (s *Server) PreviewSetRole(ctx context.Context, req PreviewSetRoleRequestObject) (PreviewSetRoleResponseObject, error) {
	if err := onlyAdmins(ctx, "change roles"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the role"))
	}
	params, err := s.Access.SetRoleParametersFor(ctx, req.Person, access.Role(req.Body.Role))
	if err != nil {
		return nil, personError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.SetRoleKind, params)
	if err != nil {
		return nil, personError(err)
	}
	return PreviewSetRole201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// PreviewDisableAccount previews the access change that disables a person.
func (s *Server) PreviewDisableAccount(ctx context.Context, req PreviewDisableAccountRequestObject) (PreviewDisableAccountResponseObject, error) {
	if err := onlyAdmins(ctx, "disable people"); err != nil {
		return nil, err
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.DisableAccountKind, access.PersonParameters{Person: req.Person})
	if err != nil {
		return nil, personError(err)
	}
	return PreviewDisableAccount201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// PreviewEnableAccount previews the access change that enables a disabled
// person again.
func (s *Server) PreviewEnableAccount(ctx context.Context, req PreviewEnableAccountRequestObject) (PreviewEnableAccountResponseObject, error) {
	if err := onlyAdmins(ctx, "enable people"); err != nil {
		return nil, err
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.EnableAccountKind, access.PersonParameters{Person: req.Person})
	if err != nil {
		return nil, personError(err)
	}
	return PreviewEnableAccount201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// PreviewReplaceName previews the access change that replaces a disabled
// person's name with a label.
func (s *Server) PreviewReplaceName(ctx context.Context, req PreviewReplaceNameRequestObject) (PreviewReplaceNameResponseObject, error) {
	if err := onlyAdmins(ctx, "replace names"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the label"))
	}
	params, err := s.Access.ReplaceNameParametersFor(ctx, req.Person, req.Body.Label, session(ctx).PersonID)
	switch {
	case errors.Is(err, access.ErrReplaced), errors.Is(err, access.ErrNotDisabled), errors.Is(err, access.ErrUsernameTaken):
		return nil, fail(http.StatusConflict, err)
	case err != nil:
		return nil, personError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.ReplaceNameKind, params)
	if err != nil {
		return nil, personError(err)
	}
	return PreviewReplaceName201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// IssueSetupCode makes a setup code for an account not yet set up, shown
// once.
func (s *Server) IssueSetupCode(ctx context.Context, req IssueSetupCodeRequestObject) (IssueSetupCodeResponseObject, error) {
	if err := onlyAdmins(ctx, "make setup codes"); err != nil {
		return nil, err
	}
	code, expires, err := s.Access.IssueSetupCode(ctx, session(ctx).PersonID, req.Person)
	switch {
	case errors.Is(err, access.ErrNoPerson):
		return nil, fail(http.StatusNotFound, err)
	case errors.Is(err, access.ErrSetUpAlready), errors.Is(err, access.ErrAccountDisabled):
		return nil, fail(http.StatusConflict, err)
	case err != nil:
		return nil, err
	}
	return IssueSetupCode201JSONResponse{Code: code, ExpiresAt: expires}, nil
}

// setupLimited bounds setup attempts from one address, with the sign-ins'
// limit, so codes cannot be guessed in bulk.
func (s *Server) setupLimited(ctx context.Context) (time.Duration, bool) {
	address, _ := ctx.Value(addressKey).(string)
	wait, ok := s.signIns.allow(address)
	return wait, !ok
}

func tooManySetups(wait time.Duration) TooManyAttemptsJSONResponse {
	seconds := max(1, int(math.Ceil(wait.Seconds())))
	return TooManyAttemptsJSONResponse{
		Body:    Error{Message: fmt.Sprintf("too many attempts from this address; try again in %d s", seconds)},
		Headers: TooManyAttemptsResponseHeaders{RetryAfter: &seconds},
	}
}

// StartSetup checks a setup code and the chosen password, and returns the
// authenticator to add.
func (s *Server) StartSetup(ctx context.Context, req StartSetupRequestObject) (StartSetupResponseObject, error) {
	if req.Body == nil {
		return StartSetup400JSONResponse{BadRequestJSONResponse{Message: "send the setup code and the password"}}, nil
	}
	if wait, limited := s.setupLimited(ctx); limited {
		return StartSetup429JSONResponse{tooManySetups(wait)}, nil
	}
	e, err := s.Access.StartAccountSetup(ctx, req.Body.Code, req.Body.Password)
	var weak *access.PasswordError
	switch {
	case errors.Is(err, access.ErrSetupCode):
		return StartSetup403JSONResponse{ForbiddenJSONResponse{Message: err.Error()}}, nil
	case errors.As(err, &weak):
		return StartSetup422JSONResponse{UnprocessableJSONResponse{Message: err.Error()}}, nil
	case err != nil:
		return nil, err
	}
	return StartSetup200JSONResponse{Username: e.Username(), Uri: e.AuthenticatorURI(), Text: e.AuthenticatorText()}, nil
}

// FinishSetup confirms the authenticator, saves the account's password and
// authenticator, and spends the setup code.
func (s *Server) FinishSetup(ctx context.Context, req FinishSetupRequestObject) (FinishSetupResponseObject, error) {
	if req.Body == nil {
		return FinishSetup400JSONResponse{BadRequestJSONResponse{Message: "send the setup code and a code from the app"}}, nil
	}
	if wait, limited := s.setupLimited(ctx); limited {
		return FinishSetup429JSONResponse{tooManySetups(wait)}, nil
	}
	err := s.Access.FinishAccountSetup(ctx, req.Body.Code, req.Body.Totp)
	switch {
	case errors.Is(err, access.ErrSetupCode):
		return FinishSetup403JSONResponse{ForbiddenJSONResponse{Message: err.Error()}}, nil
	case errors.Is(err, access.ErrWrongCode):
		return FinishSetup401JSONResponse{UnauthorizedJSONResponse{Message: "the code from the app is wrong; check the app's time, and type the next code"}}, nil
	case err != nil:
		return nil, err
	}
	return FinishSetup204Response{}, nil
}
