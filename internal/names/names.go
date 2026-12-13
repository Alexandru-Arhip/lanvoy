// Package names names people by number in the text Lanvoy keeps, as
// design/concepts/security.md describes under "Personal data": a token such
// as ⟦person:7⟧ stands for a person's name, filled in when the text is
// shown, so replacing a name with a label reaches every text at once.
package names

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Person stands for a person's name.
func Person(id int64) string { return fmt.Sprintf("⟦person:%d⟧", id) }

// User stands for a person's user name.
func User(id int64) string { return fmt.Sprintf("⟦user:%d⟧", id) }

// Requested stands for the name of an account asked for, before it exists.
func Requested(id int64) string { return fmt.Sprintf("⟦request:%d⟧", id) }

// RequestedUser stands for the user name of an account asked for.
func RequestedUser(id int64) string { return fmt.Sprintf("⟦request-user:%d⟧", id) }

// Querier reads the record.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Fill fills in the people texts name by number, in place, with their names
// as they are now.
func Fill(ctx context.Context, q Querier, texts ...*string) error {
	var list []string
	var at []*string
	for _, t := range texts {
		if t != nil && strings.Contains(*t, "⟦") {
			list, at = append(list, *t), append(at, t)
		}
	}
	if len(list) == 0 {
		return nil
	}
	var filled []string
	if err := q.QueryRow(ctx, `
		SELECT array_agg(history.named(t) ORDER BY i) FROM unnest($1::text[]) WITH ORDINALITY AS u(t, i)`, list).Scan(&filled); err != nil {
		return fmt.Errorf("name the people: %w", err)
	}
	for i, t := range at {
		*t = filled[i]
	}
	return nil
}

// FillAll fills in every text of a list, in place.
func FillAll(ctx context.Context, q Querier, list []string) error {
	at := make([]*string, len(list))
	for i := range list {
		at[i] = &list[i]
	}
	return Fill(ctx, q, at...)
}
