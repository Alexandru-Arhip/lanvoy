package mail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// Run sends act-now flags until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Round(ctx); err != nil && ctx.Err() == nil {
				slog.Error("emailing act-now flags", "error", err)
			}
		}
	}
}

// Round sends one email of the act-now flags no one acknowledged and no
// email told of yet, once the first has waited Wait and Spacing has passed
// since the last attempt. An email that cannot be sent raises the attention
// flag, with the server's answer; the flags wait for the next attempt.
func (s *Service) Round(ctx context.Context) error {
	unsent, err := s.flags.Unsent(ctx)
	if err != nil || len(unsent) == 0 {
		return err
	}
	now := s.now()
	if now.Sub(unsent[0].ActNowSince) < s.opts.Wait {
		return nil
	}
	s.mu.Lock()
	if !s.lastAttempt.IsZero() && now.Sub(s.lastAttempt) < s.opts.Spacing {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	set, err := s.currentSettings(ctx)
	if errors.Is(err, ErrNoSettings) {
		return nil
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.lastAttempt = now
	s.mu.Unlock()
	if err := Send(ctx, set.Server, flagsEmail(set, unsent, spacing(s.opts.Spacing)), now); err != nil {
		return s.flags.Raise(ctx, FlagSubject, flags.Attention, fmt.Sprintf(
			"Lanvoy could not email act-now flags: %v. It tries again every %s while act-now flags wait.",
			err, spacing(s.opts.Spacing)))
	}
	subjects := make([]string, len(unsent))
	for i, f := range unsent {
		subjects[i] = f.Subject
	}
	if err := s.flags.MarkEmailed(ctx, subjects, now); err != nil {
		return err
	}
	return s.flags.Clear(ctx, FlagSubject)
}

func spacing(d time.Duration) string {
	if d%time.Minute == 0 {
		if d == time.Minute {
			return "minute"
		}
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return d.String()
}

// flagsEmail lists the flags, each with what it is on and when it was
// raised, links to Lanvoy's flags page, and says how often emails come. It
// holds no secret: only the flags' messages.
func flagsEmail(set Settings, list []flags.Flag, every string) Message {
	subject := "Lanvoy: 1 flag to act on now"
	if len(list) > 1 {
		subject = fmt.Sprintf("Lanvoy: %d flags to act on now", len(list))
	}
	var b strings.Builder
	b.WriteString("Lanvoy raised these flags to act on now, and no one has acknowledged them yet:\n\n")
	for _, f := range list {
		fmt.Fprintf(&b, "- %s\n  ", f.Message)
		if f.Thing.Name != "" {
			fmt.Fprintf(&b, "On %s, raised", f.Thing.Name)
		} else {
			b.WriteString("Raised")
		}
		fmt.Fprintf(&b, " %s.\n\n", f.RaisedAt.UTC().Format("2 Jan 2006 15:04 MST"))
	}
	fmt.Fprintf(&b, "See every flag, and acknowledge these, at %s/flags\n\n", strings.TrimSuffix(set.Link, "/"))
	fmt.Fprintf(&b, "Lanvoy emails act-now flags that no one has acknowledged, at most once every %s.\n", every)
	return Message{From: set.Sender, To: set.Recipients, Subject: subject, Body: b.String()}
}

// Test sends a test email with the current settings; one that goes through
// clears the flag.
func (s *Service) Test(ctx context.Context) error {
	set, err := s.currentSettings(ctx)
	if err != nil {
		return err
	}
	// It names no one, so no person's name reaches the mail server.
	body := fmt.Sprintf("An admin sent this test from Lanvoy at %s.\n\nLanvoy's act-now flags reach %s.\n",
		set.Link, strings.Join(set.Recipients, ", "))
	if err := Send(ctx, set.Server, Message{From: set.Sender, To: set.Recipients, Subject: "Lanvoy: a test email", Body: body}, s.now()); err != nil {
		return err
	}
	return s.flags.Clear(ctx, FlagSubject)
}
