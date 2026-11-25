// Package certificate holds the certificate Lanvoy serves, as
// design/concepts/security.md describes: made at setup or given by the
// company, kept in the record with its private key encrypted, and replaced
// by an admin as an access change.
package certificate

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

// NeverServedLifetime is how long Lanvoy keeps a certificate given for a
// change that never served it.
const NeverServedLifetime = 24 * time.Hour

var (
	// ErrNoCertificate means the record holds no certificate to serve, as
	// before the Lanvoy machine is set up.
	ErrNoCertificate = errors.New("no certificate is set up yet; set the machine up at its console")

	// ErrNoSuchCertificate means the record holds no certificate with an id.
	ErrNoSuchCertificate = errors.New("no such certificate")
)

// Pair is a certificate, with its chain, and the private key that belongs
// to it.
type Pair struct {
	chainPEM []byte
	keyPEM   []byte
	cert     tls.Certificate
}

// Parse checks that chainPEM, the certificate followed by its intermediates,
// and keyPEM belong together, and that the certificate is valid at now.
func Parse(chainPEM, keyPEM []byte, now time.Time) (*Pair, error) {
	cert, err := tls.X509KeyPair(chainPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("the certificate and the key do not belong together: %w", err)
	}
	leaf := cert.Leaf
	switch {
	case now.Before(leaf.NotBefore):
		return nil, fmt.Errorf("the certificate is valid only from %s", leaf.NotBefore.UTC().Format(time.DateOnly))
	case now.After(leaf.NotAfter):
		return nil, fmt.Errorf("the certificate expired on %s", leaf.NotAfter.UTC().Format(time.DateOnly))
	}
	return &Pair{chainPEM: chainPEM, keyPEM: keyPEM, cert: cert}, nil
}

// Generate makes a self-signed pair for hosts, which are names or addresses.
func Generate(hosts []string, now time.Time) (*Pair, error) {
	certPEM, keyPEM, err := tlscert.Generate(hosts, now)
	if err != nil {
		return nil, fmt.Errorf("make the certificate: %w", err)
	}
	return Parse(certPEM, keyPEM, now)
}

// CheckHost refuses a certificate that does not name host, the address
// Lanvoy was opened at, so a replacement cannot shut out the person giving it.
func (p *Pair) CheckHost(host string) error {
	if err := p.cert.Leaf.VerifyHostname(host); err != nil {
		return fmt.Errorf("the certificate does not name %s, the address Lanvoy is open at", host)
	}
	return nil
}

// Fingerprint returns the certificate's SHA-256 fingerprint.
func (p *Pair) Fingerprint() string {
	return Fingerprint(p.cert.Leaf.Raw)
}

// Fingerprint writes the SHA-256 fingerprint of a certificate's DER as
// browsers show it: pairs of hexadecimal digits, with colons.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":")
}

func names(leaf *x509.Certificate) []string {
	list := append([]string{}, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		list = append(list, ip.String())
	}
	return list
}

// keyPlace binds an encrypted private key to its certificate.
func keyPlace(fingerprint string) string {
	return "private key of certificate " + fingerprint
}

// save keeps a pair in the record, its key encrypted, and returns its id. The
// same certificate given twice is kept once.
func save(ctx context.Context, db pgx.Tx, box *secrets.Box, p *Pair, now time.Time) (int64, error) {
	leaf, fp := p.cert.Leaf, p.Fingerprint()
	var id int64
	err := db.QueryRow(ctx, `
		INSERT INTO facts.certificates (chain, private_key, fingerprint, names, issuer, not_before, not_after, added_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (fingerprint) DO UPDATE SET fingerprint = EXCLUDED.fingerprint
		RETURNING id`,
		string(p.chainPEM), box.Seal(p.keyPEM, keyPlace(fp)), fp, names(leaf), leaf.Issuer.String(),
		leaf.NotBefore, leaf.NotAfter, now).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("keep the certificate: %w", err)
	}
	return id, nil
}

// markServed makes id the certificate Lanvoy serves, in the record.
func markServed(ctx context.Context, tx pgx.Tx, id int64, now time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO facts.served_certificate (certificate_id) VALUES ($1)
		ON CONFLICT (only_one) DO UPDATE SET certificate_id = EXCLUDED.certificate_id`, id); err != nil {
		return fmt.Errorf("serve the certificate: %w", err)
	}
	_, err := tx.Exec(ctx, "UPDATE facts.certificates SET served_at = $2 WHERE id = $1 AND served_at IS NULL", id, now)
	return err
}

// SaveServed keeps the pair as the certificate Lanvoy serves, within tx,
// which also creates the first admin at setup.
func (p *Pair) SaveServed(ctx context.Context, tx pgx.Tx, box *secrets.Box, now time.Time) error {
	id, err := save(ctx, tx, box, p, now)
	if err != nil {
		return err
	}
	return markServed(ctx, tx, id, now)
}

// Info describes a kept certificate, without its key.
type Info struct {
	ID          int64
	Fingerprint string
	Names       []string
	Issuer      string
	NotBefore   time.Time
	NotAfter    time.Time
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const infoColumns = "c.id, c.fingerprint, c.names, c.issuer, c.not_before, c.not_after"

func scanInfo(row pgx.Row) (Info, error) {
	var i Info
	err := row.Scan(&i.ID, &i.Fingerprint, &i.Names, &i.Issuer, &i.NotBefore, &i.NotAfter)
	return i, err
}

// Served describes the certificate Lanvoy serves, or returns ErrNoCertificate.
func Served(ctx context.Context, db queryRower) (Info, error) {
	i, err := scanInfo(db.QueryRow(ctx, "SELECT "+infoColumns+
		" FROM facts.served_certificate s JOIN facts.certificates c ON c.id = s.certificate_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNoCertificate
	}
	return i, err
}

// Service serves the certificate in the record and replaces it.
type Service struct {
	db       *pgxpool.Pool
	box      *secrets.Box
	now      func() time.Time
	serving  atomic.Pointer[tls.Certificate]
	fallback *tls.Certificate
}

// New returns a Service that keeps certificates in db, connected as the
// core's role, and their keys encrypted with box.
func New(db *pgxpool.Pool, box *secrets.Box) *Service {
	return &Service{db: db, box: box, now: time.Now}
}

// UseUntilSet serves cert while the record holds none, as a development
// build does with the certificate in its files.
func (s *Service) UseUntilSet(cert tls.Certificate) {
	s.fallback = &cert
}

// Load reads the certificate to serve from the record, or the fallback when
// the record holds none; without either, it returns ErrNoCertificate.
func (s *Service) Load(ctx context.Context) error {
	var chain string
	var sealed []byte
	var fp string
	err := s.db.QueryRow(ctx, `
		SELECT c.chain, c.private_key, c.fingerprint
		FROM facts.served_certificate sc JOIN facts.certificates c ON c.id = sc.certificate_id`).Scan(&chain, &sealed, &fp)
	if errors.Is(err, pgx.ErrNoRows) {
		if s.fallback == nil {
			return ErrNoCertificate
		}
		s.serving.Store(s.fallback)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the certificate: %w", err)
	}
	keyPEM, err := s.box.Open(sealed, keyPlace(fp))
	if err != nil {
		return fmt.Errorf("decrypt the certificate's key: %w", err)
	}
	cert, err := tls.X509KeyPair([]byte(chain), keyPEM)
	if err != nil {
		return fmt.Errorf("read the certificate: %w", err)
	}
	s.serving.Store(&cert)
	return nil
}

// GetCertificate hands TLS the certificate to serve, so a replacement takes
// effect at the next connection, without a restart.
func (s *Service) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	cert := s.serving.Load()
	if cert == nil {
		return nil, ErrNoCertificate
	}
	return cert, nil
}

// Served describes the certificate Lanvoy serves, or returns ErrNoCertificate.
func (s *Service) Served(ctx context.Context) (Info, error) {
	return Served(ctx, s.db)
}

// Add keeps a pair given for a replacement, and returns its id.
func (s *Service) Add(ctx context.Context, p *Pair) (int64, error) {
	var id int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		id, err = save(ctx, tx, s.box, p, s.now())
		return err
	})
	return id, err
}

func (s *Service) info(ctx context.Context, id int64) (Info, error) {
	i, err := scanInfo(s.db.QueryRow(ctx, "SELECT "+infoColumns+" FROM facts.certificates c WHERE c.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNoSuchCertificate
	}
	return i, err
}

// serve makes id the certificate Lanvoy serves, in the record and at once.
func (s *Service) serve(ctx context.Context, id int64) error {
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return markServed(ctx, tx, id, s.now())
	}); err != nil {
		return err
	}
	return s.Load(ctx)
}

// Sweep forgets the certificates given for a replacement that never served
// them, NeverServedLifetime after they were given.
func (s *Service) Sweep(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM facts.certificates c
		WHERE c.served_at IS NULL AND c.added_at < $1
		  AND NOT EXISTS (SELECT FROM facts.served_certificate s WHERE s.certificate_id = c.id)`,
		s.now().Add(-NeverServedLifetime))
	return err
}
