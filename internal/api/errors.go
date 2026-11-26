package api

import (
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// statusError is an error the client is told about, with its HTTP status.
type statusError struct {
	status int
	err    error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

func fail(status int, err error) error {
	return &statusError{status: status, err: err}
}

// respondError answers with a statusError's status and message, and with a
// bare 500 for anything else, which only the log explains.
func respondError(w http.ResponseWriter, r *http.Request, err error) {
	var se *statusError
	if errors.As(err, &se) {
		writeError(w, se.status, se.Error())
		return
	}
	internalError(w, r, err)
}

// changeError gives an error from the engine or the services its status, or
// none when it is not one the client caused.
func changeError(err error) (error, bool) {
	var locked *changes.LockedError
	var slowed *access.SlowedError
	var accountLocked *access.LockedError
	switch {
	case errors.Is(err, changes.ErrNoChange), errors.Is(err, machines.ErrNoMachine):
		return fail(http.StatusNotFound, err), true
	case errors.Is(err, changes.ErrNotAnApprover), errors.Is(err, access.ErrWrongCode), errors.Is(err, access.ErrNoActiveAccount):
		return fail(http.StatusForbidden, err), true
	case errors.Is(err, changes.ErrReasonNeeded):
		return fail(http.StatusBadRequest, err), true
	case errors.As(err, &slowed), errors.As(err, &accountLocked):
		return fail(http.StatusTooManyRequests, err), true
	case errors.Is(err, changes.ErrNeedsApproval), errors.Is(err, changes.ErrPreviewChanged),
		errors.Is(err, changes.ErrAlreadyStarted), errors.Is(err, changes.ErrAlreadyApproved),
		errors.Is(err, changes.ErrNoApprovalNeeded), errors.Is(err, changes.ErrNotRetryable),
		errors.Is(err, changes.ErrCannotUndo), errors.Is(err, changes.ErrHeld), errors.As(err, &locked):
		return fail(http.StatusConflict, err), true
	}
	return err, false
}

// previewError answers a preview that could not be made: a known refusal
// with its status, anything else as unprocessable, with the reason.
func previewError(err error) error {
	if mapped, ok := changeError(err); ok {
		return mapped
	}
	return fail(http.StatusUnprocessableEntity, err)
}

// startError answers a change that could not begin: a known refusal with its
// status, anything else as a conflict with the machine's state.
func startError(err error) error {
	if mapped, ok := changeError(err); ok {
		return mapped
	}
	return fail(http.StatusConflict, err)
}
