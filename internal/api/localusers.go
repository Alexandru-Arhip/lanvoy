package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// ListLocalUsers lists the local users Lanvoy created, each with the
// machines it is on.
func (s *Server) ListLocalUsers(ctx context.Context, _ ListLocalUsersRequestObject) (ListLocalUsersResponseObject, error) {
	list, err := s.Machines.LocalUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListLocalUsers200JSONResponse, len(list))
	for i, u := range list {
		on := make([]CreatedLocalUserMachine, len(u.Machines))
		for j, m := range u.Machines {
			on[j] = CreatedLocalUserMachine{Machine: m.Machine, HostName: m.HostName, Keys: localUserKeys(m.Keys), Present: m.Present}
		}
		out[i] = CreatedLocalUser{Name: u.Username, Comment: u.Comment, Machines: on}
	}
	return out, nil
}

// localUserKeys shows authorized_keys lines by fingerprint and comment.
func localUserKeys(lines []string) []LocalUserKey {
	out := make([]LocalUserKey, 0, len(lines))
	for _, line := range lines {
		key, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			continue
		}
		out = append(out, LocalUserKey{Fingerprint: ssh.FingerprintSHA256(key), Comment: strings.TrimSpace(comment)})
	}
	return out
}

// PreviewCreateLocalUser previews creating a local user on machines.
func (s *Server) PreviewCreateLocalUser(ctx context.Context, req PreviewCreateLocalUserRequestObject) (PreviewCreateLocalUserResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the name, description, keys and machines"))
	}
	params, err := machines.NewLocalUser(req.Body.Name, req.Body.Comment, req.Body.Keys, req.Body.Machines)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	p, err := s.preview(ctx, machines.CreateLocalUserKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewCreateLocalUser201JSONResponse{p}, nil
}

// PreviewLocalUserKeys previews replacing a local user's keys on machines.
func (s *Server) PreviewLocalUserKeys(ctx context.Context, req PreviewLocalUserKeysRequestObject) (PreviewLocalUserKeysResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the keys and machines"))
	}
	params, err := s.Machines.LocalUserKeysParametersFor(ctx, req.Username, req.Body.Keys, req.Body.Machines)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.LocalUserKeysKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewLocalUserKeys201JSONResponse{p}, nil
}

// PreviewRemoveLocalUser previews removing a local user and its files from
// machines.
func (s *Server) PreviewRemoveLocalUser(ctx context.Context, req PreviewRemoveLocalUserRequestObject) (PreviewRemoveLocalUserResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the machines"))
	}
	p, err := s.preview(ctx, machines.RemoveLocalUserKind, machines.RemoveLocalUserParameters{Username: req.Username, Machines: req.Body.Machines})
	if err != nil {
		return nil, err
	}
	return PreviewRemoveLocalUser201JSONResponse{p}, nil
}
