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

// signInsPerMinute bounds sign-in attempts from one address, so no one can
// keep an account locked from afar by failing on purpose, as the account's own
// slowing and locking would let them.
const signInsPerMinute = 20

// SignIn checks the user name, password and code, and sets the session cookie.
func (s *Server) SignIn(ctx context.Context, req SignInRequestObject) (SignInResponseObject, error) {
	if req.Body == nil {
		return SignIn400JSONResponse{Message: "send the user name, password and code"}, nil
	}
	address, _ := ctx.Value(addressKey).(string)
	if wait, ok := s.signIns.allow(address); !ok {
		return tooMany(wait, "too many sign-in attempts from this address"), nil
	}

	token, err := s.Access.SignIn(ctx, req.Body.Username, req.Body.Password, req.Body.Code)
	var slowed *access.SlowedError
	var locked *access.LockedError
	switch {
	case errors.Is(err, access.ErrRefused):
		return SignIn401JSONResponse{Message: err.Error()}, nil
	case errors.As(err, &slowed):
		return tooMany(slowed.Wait, err.Error()), nil
	case errors.As(err, &locked):
		return tooMany(time.Until(locked.Until), err.Error()), nil
	case err != nil:
		return nil, err
	}
	cookie := sessionCookie(token, 0)
	return SignIn204Response{Headers: SignIn204ResponseHeaders{SetCookie: &cookie}}, nil
}

// GetSession returns the current session.
func (s *Server) GetSession(ctx context.Context, _ GetSessionRequestObject) (GetSessionResponseObject, error) {
	session, ok := ctx.Value(sessionKey).(access.Session)
	if !ok {
		return nil, errors.New("no session in a request that needs one")
	}
	notices, err := s.Access.Notices(ctx, session.AccountID)
	if err != nil {
		return nil, err
	}
	out := make([]Notice, len(notices))
	for i, n := range notices {
		out[i] = Notice{Id: n.RecoveryID, At: n.At, Kind: NoticeKind(n.Kind), Person: Person{Id: n.PersonID, Name: n.PersonName}}
	}
	return GetSession200JSONResponse{
		Person:    session.PersonID,
		Name:      session.Name,
		Role:      SessionRole(session.Role),
		StartedAt: session.StartedAt,
		Notices:   out,
	}, nil
}

// DismissNotice stops showing the signed-in person a recovery.
func (s *Server) DismissNotice(ctx context.Context, request DismissNoticeRequestObject) (DismissNoticeResponseObject, error) {
	session, ok := ctx.Value(sessionKey).(access.Session)
	if !ok {
		return nil, errors.New("no session in a request that needs one")
	}
	err := s.Access.DismissNotice(ctx, session.AccountID, request.Notice)
	if errors.Is(err, access.ErrNoNotice) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return DismissNotice204Response{}, nil
}

// SignOut ends the session and clears the cookie.
func (s *Server) SignOut(ctx context.Context, _ SignOutRequestObject) (SignOutResponseObject, error) {
	token, _ := ctx.Value(tokenKey).(string)
	if err := s.Access.SignOut(ctx, token); err != nil {
		return nil, err
	}
	cookie := sessionCookie("", -1)
	return SignOut204Response{Headers: SignOut204ResponseHeaders{SetCookie: &cookie}}, nil
}

// sessionCookie carries a session: only over HTTPS, never to scripts, and
// never with requests from other sites. A negative maxAge clears it.
func sessionCookie(token string, maxAge int) string {
	return (&http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}).String()
}

func tooMany(wait time.Duration, message string) SignIn429JSONResponse {
	seconds := max(1, int(math.Ceil(wait.Seconds())))
	return SignIn429JSONResponse{TooManyAttemptsJSONResponse{
		Body:    Error{Message: fmt.Sprintf("%s; try again in %d s", message, seconds)},
		Headers: TooManyAttemptsResponseHeaders{RetryAfter: &seconds},
	}}
}
