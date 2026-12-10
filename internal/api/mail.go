package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/mail"
)

// GetMail describes how Lanvoy sends email, without the password.
func (s *Server) GetMail(ctx context.Context, _ GetMailRequestObject) (GetMailResponseObject, error) {
	var out GetMail200JSONResponse
	switch i, err := s.Mail.Current(ctx); {
	case err == nil:
		out.Settings = &MailSettings{
			Host: i.Host, Port: i.Port, Security: MailSecurity(i.Security), HasAuthority: i.HasAuthority,
			Sender: i.Sender, Recipients: i.Recipients, Link: i.Link,
		}
		if i.Username != "" {
			out.Settings.Username = &i.Username
		}
	case !errors.Is(err, mail.ErrNoSettings):
		return nil, err
	}
	return out, nil
}

// PreviewMail checks the mail server an admin gives, keeps its password
// encrypted, and previews the access change that sets the settings. Emails
// link to Lanvoy at the address the admin opened it at.
func (s *Server) PreviewMail(ctx context.Context, req PreviewMailRequestObject) (PreviewMailResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins set up email"))
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the mail server's settings"))
	}
	b := req.Body
	set := mail.Settings{
		Server: mail.Server{Host: strings.TrimSpace(b.Host), Port: b.Port, Security: mail.Security(b.Security)},
		Sender: strings.TrimSpace(b.Sender),
	}
	for _, r := range b.Recipients {
		if r = strings.TrimSpace(r); r != "" {
			set.Recipients = append(set.Recipients, r)
		}
	}
	set.Link, _ = ctx.Value(originKey).(string)
	if b.Authority != nil {
		set.Authority = *b.Authority
	}
	if b.Username != nil {
		set.Username = strings.TrimSpace(*b.Username)
	}
	if b.Password != nil {
		set.Password = *b.Password
	}
	if err := set.Validate(); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	if err := mail.Check(ctx, set.Server); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	id, err := s.Mail.Add(ctx, set)
	if err != nil {
		return nil, err
	}
	params, err := s.Mail.SetParametersFor(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.preview(ctx, mail.SetKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewMail201JSONResponse{p}, nil
}

// TestMail sends a test email at once, with the current settings.
func (s *Server) TestMail(ctx context.Context, _ TestMailRequestObject) (TestMailResponseObject, error) {
	who := session(ctx)
	if who.Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins send a test email"))
	}
	switch err := s.Mail.Test(ctx, who.Name); {
	case errors.Is(err, mail.ErrNoSettings):
		return nil, fail(http.StatusConflict, errors.New("set up email first"))
	case err != nil:
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	return TestMail204Response{}, nil
}
