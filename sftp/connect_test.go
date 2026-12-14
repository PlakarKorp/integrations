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

package sftp

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetupKnownHosts_EmptyHostKey(t *testing.T) {
	params := map[string]string{
		"host_key": "",
	}

	path, err := setupKnownHosts(params)
	require.NoError(t, err)
	assert.Empty(t, path)
}

func TestSetupKnownHosts_CreatesFile(t *testing.T) {
	hostKey := "example.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC..."
	params := map[string]string{
		"host_key": hostKey,
	}

	path, err := setupKnownHosts(params)
	require.NoError(t, err)
	require.NotEmpty(t, path)
	defer func() { _ = os.Remove(path) }()

	// Verify file exists
	_, err = os.Stat(path)
	require.NoError(t, err)

	// Verify file contains the host key with newline
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, hostKey+"\n", string(content))
}

func TestSetupKnownHosts_TemporaryFileLocation(t *testing.T) {
	hostKey := "example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHKS..."
	params := map[string]string{
		"host_key": hostKey,
	}

	path, err := setupKnownHosts(params)
	require.NoError(t, err)

	// Verify file is in temp directory
	tempDir := os.TempDir()
	assert.True(t, strings.HasPrefix(path, tempDir))

	// Verify filename contains known_hosts
	filename := path[len(tempDir):]
	fmt.Printf("Temporary known_hosts file created: %s\n", path)
	assert.Contains(t, filename, "known_hosts")

	// Cleanup
	_ = os.Remove(path)
}

func countKnownHostsTempFiles(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir(os.TempDir())
	require.NoError(t, err)

	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "known_hosts_") {
			count++
		}
	}
	return count
}

func TestSshArgs_DoesNotCreateTempFiles(t *testing.T) {
	before := countKnownHostsTempFiles(t)

	endpoint, _ := url.Parse("sftp://user@example.com/path")
	params := map[string]string{
		"host_key": "example.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC...",
	}

	for range 50 {
		sshArgs(endpoint, params, "/some/known_hosts/path")
	}

	assert.Equal(t, before, countKnownHostsTempFiles(t), "sshArgs must not create known_hosts temp files")
}

func TestSetupKnownHosts_CleanedUpAcrossRepeatedCalls(t *testing.T) {
	before := countKnownHostsTempFiles(t)

	params := map[string]string{
		"host_key": "example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHKS...",
	}

	for range 10 {
		func() {
			path, err := setupKnownHosts(params)
			require.NoError(t, err)
			defer func() { _ = os.Remove(path) }()

			_, err = os.Stat(path)
			require.NoError(t, err)
		}()
	}

	assert.Equal(t, before, countKnownHostsTempFiles(t), "no known_hosts temp file should be left behind")
}

func TestSshArgs_WithHostKey(t *testing.T) {
	endpoint, _ := url.Parse("sftp://user@example.com/path")
	params := map[string]string{
		"host_key": "example.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC...",
	}

	knownHostsFile, err := setupKnownHosts(params)
	require.NoError(t, err)
	defer func() { _ = os.Remove(knownHostsFile) }()

	args := sshArgs(endpoint, params, knownHostsFile)

	// Verify the arguments contain the necessary flags
	foundUserKnownHostsFile := false
	foundStrictHostKeyChecking := false

	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && strings.HasPrefix(args[i+1], "UserKnownHostsFile=") {
			foundUserKnownHostsFile = true
		}
		if args[i] == "-o" && args[i+1] == "StrictHostKeyChecking=yes" {
			foundStrictHostKeyChecking = true
		}
	}

	assert.True(t, foundUserKnownHostsFile, "sshArgs should include UserKnownHostsFile when host_key is provided")
	assert.True(t, foundStrictHostKeyChecking, "sshArgs should include StrictHostKeyChecking=yes when host_key is provided")

	// Cleanup any created files
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && strings.HasPrefix(args[i+1], "UserKnownHostsFile=") {
			parts := strings.Split(args[i+1], "=")
			if len(parts) == 2 {
				_ = os.Remove(parts[1])
			}
		}
	}
}

func TestSshArgs_WithoutHostKey_IgnoresHostKeyChecking(t *testing.T) {
	endpoint, _ := url.Parse("sftp://user@example.com/path")
	params := map[string]string{}

	args := sshArgs(endpoint, params, "")

	// Verify UserKnownHostsFile is NOT in args
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" {
			assert.False(t, strings.HasPrefix(args[i+1], "UserKnownHostsFile="))
		}

		if args[i] == "-o" {
			assert.False(t, strings.HasPrefix(args[i+1], "StrictHostKeyChecking="))
		}
	}
}

// precedence (StrictHostKeyChecking=yes rather than =no).
func TestSshArgs_HostKeyTakesPrecedenceOverInsecure(t *testing.T) {
	endpoint, _ := url.Parse("sftp://user@example.com/path")
	params := map[string]string{
		"host_key":                 "example.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC...",
		"insecure_ignore_host_key": "true",
	}

	knownHostsFile, err := setupKnownHosts(params)
	require.NoError(t, err)
	defer func() { _ = os.Remove(knownHostsFile) }()

	args := sshArgs(endpoint, params, knownHostsFile)

	// Find StrictHostKeyChecking setting
	var strictHostKeyValue string
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && strings.HasPrefix(args[i+1], "StrictHostKeyChecking=") {
			parts := strings.Split(args[i+1], "=")
			if len(parts) == 2 {
				strictHostKeyValue = parts[1]
			}
		}
	}

	// When host_key is provided, it should be "yes", not "no"
	assert.Equal(t, "yes", strictHostKeyValue, "host_key should take precedence and set StrictHostKeyChecking=yes")

	// Cleanup
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && strings.HasPrefix(args[i+1], "UserKnownHostsFile=") {
			parts := strings.Split(args[i+1], "=")
			if len(parts) == 2 {
				_ = os.Remove(parts[1])
			}
		}
	}
}

func TestSshArgs_InsecureMode(t *testing.T) {
	endpoint, _ := url.Parse("sftp://user@example.com/path")
	params := map[string]string{
		"insecure_ignore_host_key": "true",
	}

	args := sshArgs(endpoint, params, "")

	// Verify StrictHostKeyChecking=no is present
	found := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && args[i+1] == "StrictHostKeyChecking=no" {
			found = true
			break
		}
	}

	assert.True(t, found, "sshArgs should include StrictHostKeyChecking=no in insecure mode")
}

func TestSshArgs_BatchMode(t *testing.T) {
	endpoint, _ := url.Parse("sftp://user@example.com/path")
	params := map[string]string{}

	args := sshArgs(endpoint, params, "")

	// Verify BatchMode=yes is present
	found := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && args[i+1] == "BatchMode=yes" {
			found = true
			break
		}
	}

	assert.True(t, found, "sshArgs should always include BatchMode=yes")
}

// host_key along with other parameters like identity and username.
func TestSshArgs_WithMultipleParams(t *testing.T) {
	endpoint, _ := url.Parse("sftp://example.com:2222/path")
	params := map[string]string{
		"host_key": "example.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC...",
		"identity": "/home/user/.ssh/id_rsa",
		"username": "testuser",
	}

	knownHostsFile, err := setupKnownHosts(params)
	require.NoError(t, err)
	defer func() { _ = os.Remove(knownHostsFile) }()

	args := sshArgs(endpoint, params, knownHostsFile)

	// Verify key elements are present
	hasHostKeyFile := false
	hasIdentity := false
	hasUsername := false
	hasPort := false

	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && strings.HasPrefix(args[i+1], "UserKnownHostsFile=") {
			hasHostKeyFile = true
		}
		if args[i] == "-i" && args[i+1] == "/home/user/.ssh/id_rsa" {
			hasIdentity = true
		}
		if args[i] == "-l" && args[i+1] == "testuser" {
			hasUsername = true
		}
		if args[i] == "-p" && args[i+1] == "2222" {
			hasPort = true
		}
	}

	assert.True(t, hasHostKeyFile, "should include UserKnownHostsFile")
	assert.True(t, hasIdentity, "should include identity")
	assert.True(t, hasUsername, "should include username")
	assert.True(t, hasPort, "should include port")

	// Cleanup
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-o" && strings.HasPrefix(args[i+1], "UserKnownHostsFile=") {
			parts := strings.Split(args[i+1], "=")
			if len(parts) == 2 {
				_ = os.Remove(parts[1])
			}
		}
	}
}

// controlSockFor resolves the control socket for params against a
// private XDG_RUNTIME_DIR, so the tests never touch the real one.
func controlSockFor(t *testing.T, params map[string]string) string {
	t.Helper()

	endpoint, err := url.Parse("sftp://example.com:2222/path")
	require.NoError(t, err)

	sock, err := controlSock(endpoint, params)
	require.NoError(t, err)
	return sock
}

func withControlDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	return dir
}

func TestControlDir_PrivateToOwner(t *testing.T) {
	base := withControlDir(t)

	dir, err := controlDir()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(dir, base))

	fi, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, fi.IsDir())
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0700), fi.Mode().Perm())
	}
}

func TestControlSock_SameParamsSameSocket(t *testing.T) {
	withControlDir(t)

	params := map[string]string{
		"username":        "alice",
		"ssh_private_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nalice\n-----END OPENSSH PRIVATE KEY-----",
	}

	first := controlSockFor(t, params)
	second := controlSockFor(t, map[string]string{
		"username":        "alice",
		"ssh_private_key": params["ssh_private_key"],
	})
	assert.Equal(t, first, second)
}

func TestControlSock_PrivateKeyBindsSocket(t *testing.T) {
	withControlDir(t)

	alice := map[string]string{
		"username":        "backup",
		"ssh_private_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nalice\n-----END OPENSSH PRIVATE KEY-----",
	}
	bob := map[string]string{
		"username":        "backup",
		"ssh_private_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nbob\n-----END OPENSSH PRIVATE KEY-----",
	}

	assert.NotEqual(t, controlSockFor(t, alice), controlSockFor(t, bob),
		"same host, port and user with different private keys must not share a master")
}

func TestControlSock_IdentityContentBindsSocket(t *testing.T) {
	withControlDir(t)

	identity := filepath.Join(t.TempDir(), "id_ed25519")
	params := map[string]string{"username": "backup", "identity": identity}

	require.NoError(t, os.WriteFile(identity, []byte("alice"), 0600))
	first := controlSockFor(t, params)

	require.NoError(t, os.WriteFile(identity, []byte("bob"), 0600))
	second := controlSockFor(t, params)

	assert.NotEqual(t, first, second,
		"the same identity path with different key material must not share a master")
	assert.Equal(t, second, controlSockFor(t, params))
}

func TestControlSock_AuthSockAndHostKeyBindSocket(t *testing.T) {
	withControlDir(t)

	base := map[string]string{"username": "backup", "ssh_auth_sock": "/run/agent/a"}
	otherAgent := map[string]string{"username": "backup", "ssh_auth_sock": "/run/agent/b"}
	pinned := map[string]string{"username": "backup", "ssh_auth_sock": "/run/agent/a",
		"host_key": "example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHKS..."}

	assert.NotEqual(t, controlSockFor(t, base), controlSockFor(t, otherAgent))
	assert.NotEqual(t, controlSockFor(t, base), controlSockFor(t, pinned))
}

func TestControlSock_NoCredentialNeverReusesExistingSocket(t *testing.T) {
	withControlDir(t)

	credentialed := map[string]string{
		"username":        "backup",
		"ssh_private_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nbob\n-----END OPENSSH PRIVATE KEY-----",
	}
	existing := controlSockFor(t, credentialed)
	require.NoError(t, os.WriteFile(existing, nil, 0600))

	anonymous := map[string]string{"username": "backup"}
	assert.NotEqual(t, existing, controlSockFor(t, anonymous),
		"a connector with no credential must not find the master of one that had one")

	// An unreadable identity is no credential either.
	missing := map[string]string{"username": "backup",
		"identity": filepath.Join(t.TempDir(), "nope")}
	assert.NotEqual(t, existing, controlSockFor(t, missing))

	// Reuse is confined to this process: another process draws
	// another nonce and lands on another socket.
	inProcess := controlSockFor(t, anonymous)
	saved := processNonce
	t.Cleanup(func() { processNonce = saved })
	processNonce = []byte("another-process-nonce")
	assert.NotEqual(t, inProcess, controlSockFor(t, anonymous))
}
