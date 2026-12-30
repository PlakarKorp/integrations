/*
 * Copyright (c) 2025 Gilles Chehade <gilles@poolp.org>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package integration

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	adRealm     = "PLAKAR.TEST"
	adUser      = "plakar"
	adPassword  = "Testpass1!"
	adAdmin     = "Administrator"
	adAdminPass = "Adminpass1!"
	adSPN       = "cifs/dc"
)

// domainController is a Samba AD DC: its KDC serves Kerberos and its share
// stores NT ACLs.
type domainController struct {
	ctr      testcontainers.Container
	addr     string
	krb5conf string
}

var (
	adOnce sync.Once
	ad     domainController
	adDir  string
	errAD  error
)

// activeDirectory returns the shared domain controller, starting it on first
// use.
func activeDirectory(t *testing.T) *domainController {
	t.Helper()
	if testing.Short() {
		t.Skip("needs docker")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)

	adOnce.Do(func() { errAD = ad.start(context.Background()) })
	require.NoError(t, errAD)
	return &ad
}

func (d *domainController) start(ctx context.Context) error {
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile:     testcontainers.FromDockerfile{Context: "testdata/samba-ad"},
			ExposedPorts:       []string{"445/tcp", "88/tcp"},
			ConfigModifier:     func(c *container.Config) { c.Hostname = "dc" },
			HostConfigModifier: func(c *container.HostConfig) { c.Privileged = true },
			WaitingFor: wait.ForAll(wait.ForListeningPort("445/tcp"), wait.ForListeningPort("88/tcp")).
				WithDeadline(3 * time.Minute),
		},
		Started: true,
	})
	d.ctr = ctr
	if err != nil {
		return err
	}
	smb, err := ctr.MappedPort(ctx, "445/tcp")
	if err != nil {
		return err
	}
	kdc, err := ctr.MappedPort(ctx, "88/tcp")
	if err != nil {
		return err
	}
	d.addr = "127.0.0.1:" + smb.Port()

	if adDir, err = os.MkdirTemp("", "smb-ad"); err != nil {
		return err
	}
	d.krb5conf = filepath.Join(adDir, "krb5.conf")
	conf := fmt.Sprintf("[libdefaults]\n default_realm = %s\n udp_preference_limit = 1\n[realms]\n %s = {\n  kdc = 127.0.0.1:%s\n }\n",
		adRealm, adRealm, kdc.Port())
	return os.WriteFile(d.krb5conf, []byte(conf), 0o600)
}

func (d *domainController) stop() {
	if d.ctr != nil {
		_ = d.ctr.Terminate(context.Background(), testcontainers.StopTimeout(0))
	}
	_ = os.RemoveAll(adDir)
}

// sh runs a shell command on the domain controller, as root.
func (d *domainController) sh(t *testing.T, cmd string) string {
	t.Helper()
	code, rd, err := d.ctr.Exec(t.Context(), []string{"sh", "-c", cmd}, tcexec.Multiplexed())
	require.NoError(t, err)
	out, err := io.ReadAll(rd)
	require.NoError(t, err)
	require.Zero(t, code, "%s: %s", cmd, out)
	return string(out)
}

// fetch copies a file off the domain controller and returns its local path.
func (d *domainController) fetch(t *testing.T, p string) string {
	t.Helper()
	rd, err := d.ctr.CopyFileFromContainer(t.Context(), p)
	require.NoError(t, err)
	defer func() { _ = rd.Close() }()
	data, err := io.ReadAll(rd)
	require.NoError(t, err)
	local := filepath.Join(t.TempDir(), filepath.Base(p))
	require.NoError(t, os.WriteFile(local, data, 0o600))
	return local
}
