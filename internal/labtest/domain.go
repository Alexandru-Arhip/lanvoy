//go:build lab

package labtest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Domain is a lab machine in libvirt, whose hardware a test changes.
type Domain struct {
	t    *testing.T
	Name string
}

// NewDomain returns the lab machine name.
func NewDomain(t *testing.T, name string) *Domain {
	return &Domain{t: t, Name: name}
}

// Virsh runs virsh on the lab's libvirt and returns what it printed. Its
// context outlives the test's, so a cleanup can restore the machine.
func (d *Domain) Virsh(args ...string) string {
	d.t.Helper()
	args = append([]string{"--connect", "qemu:///system"}, args...)
	out, err := exec.CommandContext(context.WithoutCancel(d.t.Context()), "virsh", args...).CombinedOutput() //nolint:gosec // The lab test's own virsh commands.
	if err != nil {
		d.t.Fatalf("virsh %s: %v %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (d *Domain) state() string {
	d.t.Helper()
	return strings.TrimSpace(d.Virsh("domstate", d.Name))
}

// Start starts the machine.
func (d *Domain) Start() {
	d.t.Helper()
	d.Virsh("start", d.Name)
}

// Stop shuts the machine down, so what it wrote reaches its disk, and forces
// it off after two minutes.
func (d *Domain) Stop() {
	d.t.Helper()
	if d.state() == "shut off" {
		return
	}
	d.Virsh("shutdown", d.Name)
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		if d.state() == "shut off" {
			return
		}
	}
	d.Virsh("destroy", d.Name)
}

// Definition returns the machine's stored definition.
func (d *Domain) Definition() string {
	d.t.Helper()
	return d.Virsh("dumpxml", "--inactive", d.Name)
}

// Redefine stops the machine, forgets its TPM state and firmware variables,
// and defines it again as definition describes, without starting it.
func (d *Domain) Redefine(definition string) {
	d.t.Helper()
	d.Stop()
	d.Virsh("undefine", "--nvram", "--tpm", d.Name)
	dir, err := os.MkdirTemp("", "lanvoy-lab-")
	if err != nil {
		d.t.Fatalf("make a folder: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "machine.xml")
	if err := os.WriteFile(path, []byte(definition), 0o600); err != nil {
		d.t.Fatalf("write the definition: %v", err)
	}
	d.Virsh("define", path)
}

// tpmDevice is the virtual TPM in the lab's machine definitions.
var tpmDevice = regexp.MustCompile(`(?s)\s*<tpm .*?</tpm>`)

// WithoutTPM takes the TPM device out of a machine's definition.
func WithoutTPM(definition string) string {
	return tpmDevice.ReplaceAllString(definition, "")
}
