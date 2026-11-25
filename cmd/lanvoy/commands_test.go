package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("read %q as a number: %v", s, err)
	}
	return n
}

func newService(t *testing.T) (*access.Service, *recordtest.DB) {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	return access.New(db.Core, box), db
}

func TestCreateAdminSetsUpTheAuthenticatorBeforeSaving(t *testing.T) {
	t.Parallel()
	svc, db := newService(t)

	// The test answers as a person would: details first, then a code read
	// off the secret the command shows.
	inReader, inWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	term := &terminal{in: bufio.NewReader(inReader), out: outWriter, warn: io.Discard}
	term.readHidden = term.readLine

	done := make(chan error, 1)
	go func() {
		done <- createAdmin(t.Context(), svc, term)
		_ = outWriter.Close()
	}()
	go func() {
		_, _ = io.WriteString(inWriter, "Grace Example\ngrace\ncorrect horse battery\ncorrect horse battery\n")
	}()

	var shown bytes.Buffer
	lines := bufio.NewScanner(io.TeeReader(outReader, &shown))
	for lines.Scan() {
		link := strings.TrimSpace(lines.Text())
		if !strings.HasPrefix(link, "otpauth://") {
			continue
		}
		// A wrong code first, then the right one.
		right := totpCodeFromLink(t, link)
		wrong := fmt.Sprintf("%06d", (atoi(t, right)+1)%1000000)
		go func() { _, _ = io.WriteString(inWriter, wrong+"\n"+right+"\n") }()
	}

	if err := <-done; err != nil {
		t.Fatalf("create-admin: %v\n%s", err, shown.String())
	}
	for _, want := range []string{"That code is wrong", "Admin grace is created"} {
		if !strings.Contains(shown.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, shown.String())
		}
	}
	if strings.Contains(shown.String(), "correct horse battery") {
		t.Error("the output shows the password")
	}

	var role string
	if err := db.Superuser.QueryRow(t.Context(),
		"SELECT role FROM accounts.accounts WHERE username = 'grace'").Scan(&role); err != nil {
		t.Fatalf("read the account: %v", err)
	}
	if role != string(access.Admin) {
		t.Errorf("the account's role is %q, want %q", role, access.Admin)
	}
}

func TestCreateAdminRefusesDifferentPasswords(t *testing.T) {
	t.Parallel()
	svc, db := newService(t)
	var out bytes.Buffer
	term := newTestTerminal("Grace Example\ngrace\ncorrect horse battery\ncorrect horse batterz\n", &out)

	if err := createAdmin(t.Context(), svc, term); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("returned %v, want the passwords refused", err)
	}
	var accounts int
	if err := db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM accounts.accounts").Scan(&accounts); err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	if accounts != 0 {
		t.Errorf("%d accounts were saved, want none", accounts)
	}
}

func TestCreateAdminRefusesBeforeAskingOnceAnAdminExists(t *testing.T) {
	t.Parallel()
	svc, _ := newService(t)
	ctx := t.Context()
	admin, err := svc.StartFirstAdmin(ctx, "Grace Example", "grace", "correct horse battery")
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	if err := svc.FinishFirstAdmin(ctx, admin, totpCodeFromLink(t, admin.AuthenticatorURI())); err != nil {
		t.Fatalf("finish the first admin: %v", err)
	}

	var out bytes.Buffer
	if err := createAdmin(ctx, svc, newTestTerminal("", &out)); !errors.Is(err, access.ErrAdminExists) {
		t.Errorf("returned %v, want ErrAdminExists", err)
	}
	if out.Len() != 0 {
		t.Errorf("asked %q before refusing, want nothing", out.String())
	}
}

// totpCodeFromLink returns the current code for the secret in an otpauth link.
func totpCodeFromLink(t *testing.T, link string) string {
	t.Helper()
	uri, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse the link: %v", err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(uri.Query().Get("secret"))
	if err != nil {
		t.Fatalf("decode the secret: %v", err)
	}
	return totp.Code(secret, totp.Step(time.Now()))
}
