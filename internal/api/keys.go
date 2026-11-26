package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
)

func sshKeys(list []access.Key) []SSHKey {
	out := make([]SSHKey, len(list))
	for i, k := range list {
		out[i] = SSHKey{Fingerprint: k.Fingerprint, Comment: k.Comment, AddedAt: k.AddedAt}
	}
	return out
}

// ListOwnKeys lists the SSH keys in the signed-in person's profile.
func (s *Server) ListOwnKeys(ctx context.Context, _ ListOwnKeysRequestObject) (ListOwnKeysResponseObject, error) {
	keys, err := s.Access.Keys(ctx, session(ctx).PersonID)
	if err != nil {
		return nil, err
	}
	return ListOwnKeys200JSONResponse(sshKeys(keys)), nil
}

// previewOwnKeys confirms the person's fresh code, then previews the change
// to their keys: a stolen session alone plants or removes no key.
func (s *Server) previewOwnKeys(ctx context.Context, code string, params func() (access.SetKeysParameters, error)) (PreviewedJSONResponse, error) {
	if err := s.Access.ConfirmSecondFactor(ctx, session(ctx).PersonID, code); err != nil {
		if errors.Is(err, access.ErrWrongCode) {
			return PreviewedJSONResponse{}, fail(http.StatusForbidden, errors.New("the code from the authenticator is wrong"))
		}
		return PreviewedJSONResponse{}, previewError(err)
	}
	p, err := params()
	if err != nil {
		return PreviewedJSONResponse{}, fail(http.StatusUnprocessableEntity, err)
	}
	return s.preview(ctx, access.SetKeysKind, p)
}

// PreviewAddOwnKey previews adding a key to one's profile.
func (s *Server) PreviewAddOwnKey(ctx context.Context, req PreviewAddOwnKeyRequestObject) (PreviewAddOwnKeyResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusUnprocessableEntity, errors.New("send the key and a code"))
	}
	me := session(ctx).PersonID
	p, err := s.previewOwnKeys(ctx, req.Body.Code, func() (access.SetKeysParameters, error) {
		return s.Access.AddKeyParameters(ctx, me, me, req.Body.Key)
	})
	if err != nil {
		return nil, err
	}
	return PreviewAddOwnKey201JSONResponse{p}, nil
}

// PreviewRemoveOwnKey previews removing a key from one's profile.
func (s *Server) PreviewRemoveOwnKey(ctx context.Context, req PreviewRemoveOwnKeyRequestObject) (PreviewRemoveOwnKeyResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusUnprocessableEntity, errors.New("send the key's fingerprint and a code"))
	}
	me := session(ctx).PersonID
	p, err := s.previewOwnKeys(ctx, req.Body.Code, func() (access.SetKeysParameters, error) {
		return s.Access.RemoveKeyParameters(ctx, me, me, req.Body.Fingerprint)
	})
	if err != nil {
		return nil, err
	}
	return PreviewRemoveOwnKey201JSONResponse{p}, nil
}

// PreviewRemovePersonKey previews an admin removing a key from someone's
// profile: an access change.
func (s *Server) PreviewRemovePersonKey(ctx context.Context, req PreviewRemovePersonKeyRequestObject) (PreviewRemovePersonKeyResponseObject, error) {
	if err := onlyAdmins(ctx, "remove someone's keys"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusUnprocessableEntity, errors.New("send the key's fingerprint"))
	}
	if _, err := s.Access.Person(ctx, req.Person); err != nil {
		return nil, personError(err)
	}
	params, err := s.Access.RemoveKeyParameters(ctx, req.Person, session(ctx).PersonID, req.Body.Fingerprint)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	p, err := s.preview(ctx, access.SetKeysKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRemovePersonKey201JSONResponse{p}, nil
}
