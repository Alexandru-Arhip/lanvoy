package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"filippo.io/age"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

const (
	// restoreDir is where the console downloads the backup to restore,
	// still encrypted to the recovery key.
	restoreDir = defaultStateDirectory + "/restore"

	// restoreSocket is where systemd starts the restore helper for the
	// console; only the lanvoy user may connect.
	restoreSocket = "/run/lanvoy/restore.sock"

	// restoreDatabase holds the restored record until it replaces the
	// machine's, so a restore that fails leaves the machine as it was.
	restoreDatabase = "lanvoy_restore"

	// dataKeyCredential is the data key, sealed to the machine's TPM.
	dataKeyCredential = defaultStateDirectory + "/data-key.cred"
)

// restoreRequest is what the console sends the restore helper: the
// downloaded backup and the recovery key, which never touches the disk.
type restoreRequest struct {
	Backup      string `json:"backup"`
	RecoveryKey string `json:"recoveryKey"`
}

// restoreReply is one line the helper sends back: a step it begins, or how
// the restore ended.
type restoreReply struct {
	Step  string `json:"step,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Error string `json:"error,omitempty"`
}

// restoreHelperCommand restores a fresh Lanvoy machine from a backup, as
// root, for the console, which runs as the lanvoy user: systemd starts it for
// each connection to restoreSocket, with the connection as its input and
// output.
func restoreHelperCommand(ctx context.Context, _ func(string) string, t *terminal) error {
	reply := func(r restoreReply) {
		line, _ := json.Marshal(r)
		t.show("%s\n", line)
	}
	err := machinePaths.restore(ctx, t.in, func(step string) { reply(restoreReply{Step: step}) })
	if err != nil {
		reply(restoreReply{Error: err.Error()})
		return err
	}
	reply(restoreReply{Done: true})
	// The consoles start again with the restored data key; one of them is
	// waiting for this reply.
	return exec.CommandContext(ctx, "systemctl", "try-restart", "--no-block",
		"getty@tty1.service", "serial-getty@ttyS0.service").Run()
}

// restorePaths are where the helper finds the machine's state; tests point
// them elsewhere.
type restorePaths struct {
	setUp   string // The mark that the machine is set up.
	backups string // The folder the console downloads backups to.
}

var machinePaths = restorePaths{setUp: filepath.Join(defaultStateDirectory, setUpFile), backups: restoreDir}

// restore reads one request from in and carries it out, telling each step it
// begins. It refuses on a machine already set up, and checks the request
// before it touches anything.
func (paths restorePaths) restore(ctx context.Context, in *bufio.Reader, step func(string)) (err error) {
	if _, err := os.Stat(paths.setUp); err == nil {
		return errors.New("this machine is set up already; a restore replaces only a fresh machine's record")
	}
	line, err := in.ReadString('\n')
	if err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	var req restoreRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	if filepath.Dir(filepath.Clean(req.Backup)) != paths.backups {
		return fmt.Errorf("the backup to restore is in %s", paths.backups)
	}
	identity, err := age.ParseX25519Identity(recovery.Normalize(req.RecoveryKey))
	if err != nil {
		return recovery.ErrMistyped
	}
	f, err := os.Open(filepath.Clean(req.Backup))
	if err != nil {
		return fmt.Errorf("open the backup: %w", err)
	}
	defer func() { _ = f.Close() }()
	archive, err := backups.Open(f, identity)
	if err != nil {
		return err
	}

	// Until the swap, the machine's own record and key stay as they are.
	newKey := dataKeyCredential + ".new"
	swapped := false
	defer func() {
		if !swapped {
			_ = psql(ctx, nil, "DROP DATABASE IF EXISTS "+restoreDatabase+" WITH (FORCE)")
			_ = os.Remove(newKey)
		}
	}()

	step("Restoring the record")
	if err := psql(ctx, nil, "DROP DATABASE IF EXISTS "+restoreDatabase+" WITH (FORCE)"); err != nil {
		return err
	}
	if err := psql(ctx, nil, "CREATE DATABASE "+restoreDatabase); err != nil {
		return err
	}
	if err := asPostgres(ctx, archive.Record, nil, "pg_restore", "--exit-on-error", "--single-transaction", "--no-password",
		"--dbname="+machineDatabaseURL(restoreDatabase)); err != nil {
		return fmt.Errorf("restore the record: %w", err)
	}

	step("Bringing the record up to date")
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := asPostgres(ctx, nil, nil, "env", migrationURLVariable+"="+machineDatabaseURL(restoreDatabase), self, "migrate"); err != nil {
		return fmt.Errorf("bring the record up to date: %w", err)
	}

	step("Sealing the data key to this machine's TPM")
	var copyText bytes.Buffer
	if err := asPostgres(ctx, nil, &copyText, "psql", "--quiet", "--no-psqlrc", "--tuples-only", "--no-align",
		"--dbname="+machineDatabaseURL(restoreDatabase),
		"--command=SELECT encode(data_key, 'base64') FROM facts.recovery_key"); err != nil {
		return fmt.Errorf("read the data key's copy: %w", err)
	}
	sealedCopy, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(copyText.String()), ""))
	if err != nil || len(sealedCopy) == 0 {
		return errors.New("the backup holds no copy of the data key")
	}
	opened, err := age.Decrypt(bytes.NewReader(sealedCopy), identity)
	if err != nil {
		return errors.New("the recovery key does not open the backup's copy of the data key")
	}
	dataKey, err := io.ReadAll(opened)
	if err != nil || len(dataKey) != secrets.KeySize {
		return errors.New("the backup's copy of the data key is damaged")
	}
	seal := exec.CommandContext(ctx, "systemd-creds", "encrypt", "--with-key=tpm2", "--tpm2-pcrs=", "--name=data-key", "-", newKey)
	seal.Stdin = bytes.NewReader(dataKey)
	if out, err := seal.CombinedOutput(); err != nil {
		return fmt.Errorf("seal the data key to the TPM: %w: %s", err, bytes.TrimSpace(out))
	}

	step("Replacing this machine's record")
	if err := psql(ctx, nil, "DROP DATABASE IF EXISTS lanvoy WITH (FORCE)"); err != nil {
		return err
	}
	if err := psql(ctx, nil, "ALTER DATABASE "+restoreDatabase+" RENAME TO lanvoy"); err != nil {
		return err
	}
	swapped = true
	if err := os.Rename(newKey, dataKeyCredential); err != nil {
		return fmt.Errorf("keep the sealed data key: %w", err)
	}
	if len(archive.Settings) > 0 {
		if err := writeOwned(settingsFile, archive.Settings, 0o640, "root", "lanvoy"); err != nil {
			return fmt.Errorf("write the settings: %w", err)
		}
	}
	if err := writeOwned(paths.setUp, nil, 0o600, "lanvoy", "lanvoy"); err != nil {
		return fmt.Errorf("mark the machine as set up: %w", err)
	}
	_ = os.Remove(filepath.Clean(req.Backup))
	return nil
}

// machineDatabaseURL addresses a database on the machine's PostgreSQL, over
// its local socket.
func machineDatabaseURL(name string) string {
	return "postgres:///" + name + "?host=/run/postgresql"
}

// asPostgres runs a command as PostgreSQL's administrator, with stdin as its
// input and its output to stdout when given.
func asPostgres(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "runuser", append([]string{"-u", "postgres", "--"}, args...)...) //nolint:gosec // The helper's own commands.
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}

// psql runs one statement as PostgreSQL's administrator.
func psql(ctx context.Context, stdout io.Writer, statement string) error {
	return asPostgres(ctx, nil, stdout, "psql", "--quiet", "--no-psqlrc", "--set=ON_ERROR_STOP=1",
		"--dbname="+machineDatabaseURL("postgres"), "--command="+statement)
}

// writeOwned writes a file in place of another, with its mode and owners.
func writeOwned(path string, content []byte, mode os.FileMode, owner, group string) error {
	u, err := user.Lookup(owner)
	if err != nil {
		return err
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(g.Gid)
	temp := path + ".new"
	if err := os.WriteFile(temp, content, mode); err != nil {
		return err
	}
	if err := os.Chown(temp, uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(temp, mode); err != nil {
		return err
	}
	return os.Rename(temp, path)
}
