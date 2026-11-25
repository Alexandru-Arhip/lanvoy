package changes

import (
	"context"
	"errors"
	"fmt"
)

// Undoer is an action that another action reverses, such as setting a time
// zone back to the one it replaced.
type Undoer interface {
	// Undo returns the kind and parameters of the action that reverses
	// this one.
	Undo() (kind string, parameters any)
}

// ErrCannotUndo means a change cannot be undone: it has done nothing yet, a
// step it completed cannot be undone, or its action has no reverse.
var ErrCannotUndo = errors.New("the change cannot be undone")

// Undo previews, as a new change, the action that reverses a finished or
// stopped change, as design/concepts/changes.md describes. The new change
// names the one it undoes, and is approved and run like any other.
func (e *Engine) Undo(ctx context.Context, changeID, requestedBy int64) (Preview, error) {
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return Preview{}, err
	}
	switch stored.report.State {
	case Succeeded, Failed, Interrupted:
	case Previewed, Running:
		return Preview{}, fmt.Errorf("%w: it is %s", ErrCannotUndo, stored.report.State)
	}

	completed := 0
	for _, s := range stored.report.Steps {
		if s.Result != Done {
			continue
		}
		if !s.Effects.Undoable {
			return Preview{}, fmt.Errorf("%w: step %d cannot be undone", ErrCannotUndo, s.Position)
		}
		completed++
	}
	if completed == 0 {
		return Preview{}, fmt.Errorf("%w: it completed no step", ErrCannotUndo)
	}

	build, ok := e.kinds[stored.kind]
	if !ok {
		return Preview{}, fmt.Errorf("no action of kind %q", stored.kind)
	}
	action, err := build(stored.parameters)
	if err != nil {
		return Preview{}, fmt.Errorf("build the action: %w", err)
	}
	undoer, ok := action.(Undoer)
	if !ok {
		return Preview{}, fmt.Errorf("%w: its action has no reverse", ErrCannotUndo)
	}
	kind, parameters := undoer.Undo()
	return e.preview(ctx, requestedBy, kind, parameters, changeID)
}
