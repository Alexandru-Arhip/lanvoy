package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/api"
	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/copies"
	"github.com/Alexandru-Arhip/lanvoy/internal/events"
	"github.com/Alexandru-Arhip/lanvoy/internal/export"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/mail"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
	"github.com/Alexandru-Arhip/lanvoy/internal/probe"
	"github.com/Alexandru-Arhip/lanvoy/internal/requirements"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
	terminals "github.com/Alexandru-Arhip/lanvoy/internal/terminal"
	"github.com/Alexandru-Arhip/lanvoy/internal/updates"
	"github.com/Alexandru-Arhip/lanvoy/internal/webui"
	"github.com/Alexandru-Arhip/lanvoy/web"
)

// Settings of serve.
const (
	certVariable      = "LANVOY_TLS_CERT"
	tlsKeyVariable    = "LANVOY_TLS_KEY"
	listenVariable    = "LANVOY_LISTEN"
	bootImageVariable = "LANVOY_BOOT_IMAGE"

	// defaultListen keeps a forgotten setting from serving the whole
	// network.
	defaultListen = "127.0.0.1:8443"

	sweepInterval   = time.Hour
	shutdownTimeout = 10 * time.Second
)

// serveCommand runs the core: it marks the changes a stop cut off as
// interrupted, observes the machines, and serves the API over HTTPS until it
// is stopped.
func serveCommand(ctx context.Context, getenv func(string) string, t *terminal) error {
	url := getenv(databaseURLVariable)
	if url == "" {
		return fmt.Errorf("%s is not set", databaseURLVariable)
	}
	key, err := dataKey(getenv, t.warn)
	if err != nil {
		return err
	}
	box, err := secrets.New(key)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}

	certs := certificate.New(pool, box)
	if err := loadCertificate(ctx, certs, getenv, t.warn); err != nil {
		return err
	}

	// Observation and the engine publish what changed, for live state.
	broker := events.NewBroker()
	acc := access.New(pool, box)
	mach := machines.New(pool, box, sshconn.Client{})
	mach.OnMachine(func(id int64) { broker.Publish(events.Event{Kind: events.Machine, ID: id}) })
	mach.OnCluster(func(id int64) { broker.Publish(events.Event{Kind: events.Cluster, ID: id}) })
	mach.OnKubernetes(func(id int64) { broker.Publish(events.Event{Kind: events.Kubernetes, ID: id}) })
	fl := flags.New(pool)
	mach.UseFlags(fl)
	acc.UseMachines(mach)
	term := terminals.New(pool, box, mach, acc)
	mach.UseTerminalAuthority(term.AuthorityKey)
	acc.OnAccessLost(term.CloseFor)
	addresses := plan.New(pool)
	addresses.OnChange(func() { broker.Publish(events.Event{Kind: events.Plan}) })
	addresses.UseProber(probe.New(mach))
	addresses.UseFlags(fl)
	mach.OnRound(addresses.Round)
	mach.UseAddresses(addresses)
	mach.UseDNS(addresses)
	fl.OnChange(func() { broker.Publish(events.Event{Kind: events.Flag}) })
	// Each start, which follows setup and every boot, measures the machine
	// against the production tier of its requirements.
	if err := requirements.Check(ctx, "/", fl); err != nil {
		slog.Warn("measuring the Lanvoy machine against its requirements", "error", err)
	}
	images := catalog.New(pool, imagesDirectory(getenv))
	images.UseFlags(fl)
	images.OnChange(func() { broker.Publish(events.Event{Kind: events.Catalog}) })
	assets := inventory.New(pool)
	assets.UseFlags(fl)
	assets.OnChange(func() { broker.Publish(events.Event{Kind: events.Inventory}) })
	mach.UseAssets(assets)
	nts := notes.New(pool)
	nts.OnChange(func() { broker.Publish(events.Event{Kind: events.Note}) })
	assets.OnOutOfUse(func(ctx context.Context, machine, person int64) {
		if err := mach.LeaveIfDone(ctx, machine, person); err != nil {
			slog.Error("a wiped machine leaving", "machine", machine, "error", err)
		}
	})
	backup := backups.New(pool, box, fl, backups.Options{Dump: pgDump(url), Settings: settingsFile, Version: version})
	backup.OnChange(func() { broker.Publish(events.Event{Kind: events.Backup}) })
	upd := updates.New(pool, backup, fl, updates.Options{Helper: updateSocket, Marker: updateMarker, Outcomes: updateOutcomes})
	mailer := mail.New(pool, box, fl, mail.DefaultOptions)
	upd.OnChange(func() { broker.Publish(events.Event{Kind: events.Update}) })
	kinds := mach.Kinds()
	maps.Copy(kinds, certs.Kinds())
	maps.Copy(kinds, backup.Kinds())
	maps.Copy(kinds, upd.Kinds())
	maps.Copy(kinds, mailer.Kinds())
	maps.Copy(kinds, acc.Kinds())
	maps.Copy(kinds, term.Kinds())
	maps.Copy(kinds, addresses.Kinds())
	maps.Copy(kinds, images.Kinds())
	world := model.New(pool, mach, addresses, assets, fl, nts)
	exporter := export.New(pool, box, world, fl, mach, backup, mailer, term, acc, certs)
	exporter.OnChange(func() { broker.Publish(events.Event{Kind: events.Export}) })
	maps.Copy(kinds, exporter.Kinds())
	// Replacing a name, or redacting a note's version, reaches the copies
	// Lanvoy wrote beyond the record's rows.
	cop := copies.New(pool, upd, backup, exporter)
	acc.UseCopies(cop)
	nts.UseCopies(cop)
	maps.Copy(kinds, nts.Kinds())
	engine := changes.New(pool, acc, kinds)
	upd.UseEngine(engine)
	engine.OnChange(func(id int64) { broker.Publish(events.Event{Kind: events.Change, ID: id}) })
	if err := engine.Recover(ctx); err != nil {
		return err
	}

	listen := getenv(listenVariable)
	if listen == "" {
		listen = defaultListen
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listen, err)
	}
	// Management interfaces fetch the copies of images Lanvoy makes for
	// one use from the address and port it serves on.
	copies, err := media.New(stateDirectory(getenv, "media"), listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		return err
	}
	mach.UseMedia(copies)
	mach.UseImages(images)
	if path := getenv(bootImageVariable); path != "" {
		mach.UseBootImage(path)
	}
	// The background ends after the last request, and with it the changes
	// still running, which end interrupted.
	background, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	// A USB stick's boot image tells Lanvoy it has started at the port it
	// serves on, trusting the public key of the certificate it serves.
	mach.UseSticks(background, listener.Addr().(*net.TCPAddr).Port, func() (*x509.Certificate, error) {
		cert, err := certs.GetCertificate(nil)
		if err != nil {
			return nil, err
		}
		if cert.Leaf != nil {
			return cert.Leaf, nil
		}
		return x509.ParseCertificate(cert.Certificate[0])
	})
	apiServer := api.New(api.Options{
		DB: pool, Access: acc, Machines: mach, Certificates: certs, Backups: backup, Flags: fl, Mail: mailer, Updates: upd, Terminal: term, Plan: addresses,
		Catalog: images, Inventory: assets, Model: world, Notes: nts, Export: exporter, Engine: engine, Events: broker,
		Background: background,
	})
	routes := http.NewServeMux()
	routes.Handle(api.BasePath+"/", apiServer.Handler())
	routes.Handle(media.Path, copies)
	routes.Handle(machines.AnnouncePath, mach.AnnounceHandler())
	routes.Handle("/", webui.Handler(web.Files()))
	server := &http.Server{
		Handler:           routes,
		TLSConfig:         &tls.Config{GetCertificate: certs.GetCertificate, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	var wg sync.WaitGroup
	wg.Go(func() { mach.Observe(background) })
	wg.Go(func() { sweep(background, mach, certs, mailer) })
	wg.Go(func() { mailer.Run(background) })
	wg.Go(func() { exporter.Run(background, time.Minute) })
	wg.Go(func() { backup.Run(background) })
	wg.Go(func() { upd.Run(background) })
	wg.Go(func() { addresses.RunScans(background) })
	wg.Go(func() { addresses.RunDNSChecks(background) })
	wg.Go(func() { images.Run(background) })
	wg.Go(func() { assets.Run(background) })

	served := make(chan error, 1)
	go func() { served <- server.ServeTLS(listener, "", "") }()
	t.show("Lanvoy serves https://%s\n", listener.Addr())

	select {
	case err = <-served:
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		err = server.Shutdown(shutdown)
		cancel()
	}
	stop()
	// Open terminals hold their WebSockets past the server's shutdown; they
	// close, and their sessions are recorded as closed.
	term.CloseAll()
	apiServer.Wait()
	wg.Wait()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	t.show("Lanvoy stopped.\n")
	return nil
}

// pgDump dumps the record with pg_dump, in its archive format, as the
// core's role, which reads every table.
// imagesDirectory is where the catalog's images stay: in the folder systemd
// gives the service on the Lanvoy machine, or under .dev when developing.
func imagesDirectory(getenv func(string) string) string {
	return stateDirectory(getenv, "images")
}

// stateDirectory returns a folder of Lanvoy's state: under systemd's state
// directory, or under .dev for a development build.
func stateDirectory(getenv func(string) string, name string) string {
	if dir := getenv(stateDirectoryVariable); dir != "" {
		return filepath.Join(dir, name)
	}
	return filepath.Join(".dev", name)
}

func pgDump(url string) backups.Dumper {
	return func(ctx context.Context, w io.Writer) error {
		cmd := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--dbname="+url) //nolint:gosec // The operator's own database setting.
		cmd.Stdout = w
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
}

// sweep forgets the credentials, the certificates and the mail settings that
// waited too long, every hour.
func sweep(ctx context.Context, mach *machines.Service, certs *certificate.Service, mailer *mail.Service) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = mach.ForgetExpiredCredentials(ctx)
			_ = certs.Sweep(ctx)
			_ = mailer.Sweep(ctx)
		}
	}
}
