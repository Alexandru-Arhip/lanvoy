package flags

import (
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestAFlagIsRaisedChangedAndCleared(t *testing.T) {
	t.Parallel()
	s := New(recordtest.New(t).Core)
	ctx := t.Context()
	changes := 0
	s.OnChange(func() { changes++ })

	if err := s.Raise(ctx, "backups", Attention, "a backup is late"); err != nil {
		t.Fatalf("raise: %v", err)
	}
	_ = s.Raise(ctx, "certificate", Attention, "the certificate expires soon")
	_ = s.Raise(ctx, "backups", ActNow, "no backup in 26 hours")
	_ = s.Raise(ctx, "backups", ActNow, "no backup in 26 hours") // No change.
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0].Subject != "backups" || list[0].Level != ActNow || list[0].Message != "no backup in 26 hours" {
		t.Errorf("the flags are %+v, %v; want the backups first, to act on now", list, err)
	}
	if changes != 3 {
		t.Errorf("%d changes were told, want 3", changes)
	}

	_ = s.Clear(ctx, "backups")
	_ = s.Clear(ctx, "backups") // Already clear.
	if list, _ := s.List(ctx); len(list) != 1 || list[0].Subject != "certificate" {
		t.Errorf("after clearing, the flags are %+v, want the certificate's alone", list)
	}
	if changes != 4 {
		t.Errorf("%d changes were told, want 4", changes)
	}
}
