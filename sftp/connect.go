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
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

func controlDir() (string, error) {
	var base string

	if run := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(run) {
		base = run
	} else if cache, err := os.UserCacheDir(); err != nil {
		return "", fmt.Errorf("cannot locate a private cache directory: %w", err)
	} else {
		base = cache
	}

	dir := filepath.Join(base, "plakar", "ssh")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}

	// MkdirAll is happy with a directory that already exists, whoever owns
	// it and whatever its mode is, so check what we ended up with.
	if err := checkPrivateDir(dir); err != nil {
		return "", err
	}

	return dir, nil
}

// processNonce salts the control socket name of a connection that
// presents no credential of its own.  Such a connection authenticates
// with whatever the environment provides (an inherited agent, keys in
// ~/.ssh), so nothing in its parameters tells it apart from any other
// connection to the same host: a master it opens is reused within this
// process only.
var processNonce = func() []byte {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("cannot generate control socket nonce: %v", err))
	}
	return b
}()

// controlKey hashes everything that decides which server a connection
// talks to and who it is to that server.  Two connections share a
// master only if they share a key, so the credential material itself is
// part of it, not only the parameters that name it: a connection
// without a key must not ride the master of one that had one.
func controlKey(endpoint *url.URL, params map[string]string) []byte {
	h := sha256.New()
	field := func(name, value string) {
		// hash.Hash never returns an error from Write.
		_, _ = fmt.Fprintf(h, "%s=%d:%s;", name, len(value), value)
	}

	field("endpoint", endpoint.String())
	field("username", params["username"])
	field("host_key", params["host_key"])
	field("insecure_ignore_host_key", params["insecure_ignore_host_key"])

	credentialed := false

	if key := params["ssh_private_key"]; key != "" {
		field("ssh_private_key", key)
		credentialed = true
	}

	if id := params["identity"]; id != "" {
		field("identity", id)
		if content, err := readIdentity(id); err == nil {
			field("identity_content", string(content))
			credentialed = true
		}
	}

	if sock := params["ssh_auth_sock"]; sock != "" {
		field("ssh_auth_sock", sock)
		credentialed = true
	}

	if !credentialed {
		field("nonce", string(processNonce))
	}

	return h.Sum(nil)
}

// readIdentity reads an identity file the way ssh would find it,
// expanding a leading ~ to the home directory.
func readIdentity(path string) ([]byte, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, path[1:])
	}
	return os.ReadFile(path)
}

func controlSock(endpoint *url.URL, params map[string]string) (string, error) {
	dir, err := controlDir()
	if err != nil {
		return "", err
	}

	// ssh binds the socket under a temporary name 17 bytes longer than
	// this one, within the ~104 byte limit on a socket path, so keep the
	// name short: 96 bits of the key in 16 characters.
	sum := controlKey(endpoint, params)
	name := base64.RawURLEncoding.EncodeToString(sum[:12])
	return filepath.Join(dir, name+".sock"), nil
}

func setupPrivateKey(params map[string]string) error {
	key := params["ssh_private_key"]
	if key == "" {
		return nil
	}

	ttl := params["ssh_private_key_ttl"]
	if ttl == "" {
		ttl = "5s"
	}

	cmd := exec.Command("ssh-add", "-t", ttl, "-")
	if sshAuthSock := params["ssh_auth_sock"]; sshAuthSock != "" {
		cmd.Env = append(cmd.Environ(), "SSH_AUTH_SOCK="+sshAuthSock)
	}

	cmd.Stdin = strings.NewReader(key + "\n")

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to add key: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}

func setupKnownHosts(params map[string]string) (string, error) {
	hostKey := params["host_key"]
	if hostKey == "" {
		return "", nil
	}

	// Write host_key to a temporary file
	tmpfile, err := os.CreateTemp("", "known_hosts_*")
	if err != nil {
		return "", fmt.Errorf("failed to create temporary known_hosts file: %w", err)
	}

	if _, err := tmpfile.WriteString(hostKey + "\n"); err != nil {
		return "", fmt.Errorf("failed to write to temporary known_hosts file: %w", err)
	}
	if err := tmpfile.Close(); err != nil {
		return "", fmt.Errorf("failed to close temporary known_hosts file: %w", err)
	}

	return tmpfile.Name(), nil
}
func sshArgs(endpoint *url.URL, params map[string]string, knownHostsFile string) []string {
	// Non-interactive: fail fast instead of hanging on passphrase/host-key prompt
	args := []string{"-o", "BatchMode=yes"}

	if params["insecure_ignore_host_key"] == "true" {
		args = append(args, "-o", "StrictHostKeyChecking=no")
		// args = append(args, "-o", "UserKnownHostsFile=/dev/null") ?
	}

	if knownHostsFile != "" {
		args = append(args, "-o", "UserKnownHostsFile="+knownHostsFile)
		args = append(args, "-o", "StrictHostKeyChecking=yes")
	}

	if id := params["identity"]; id != "" {
		args = append(args, "-i", id)
	}

	if endpoint.User != nil {
		args = append(args, "-l", endpoint.User.Username())
	} else if params["username"] != "" {
		args = append(args, "-l", params["username"])
	}

	if p := endpoint.Port(); p != "" {
		args = append(args, "-p", p)
	}

	return args
}

func checkMaster(sock string) error {
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return fmt.Errorf("ssh master not up; failed to connect: %w", err)
	}
	_ = conn.Close()
	return nil
}

func startMaster(endpoint *url.URL, params map[string]string, host, sock, knownHostsFile string) error {
	args := sshArgs(endpoint, params, knownHostsFile)
	args = append(args,
		"-N", "-f", "-S", sock,
		"-o", "ControlMaster=yes",
		"-o", "ControlPersist=10m",
		"--", host,
	)

	cmd := exec.Command("ssh", args...)
	if sshAuthSock := params["ssh_auth_sock"]; sshAuthSock != "" {
		cmd.Env = append(cmd.Environ(), "SSH_AUTH_SOCK="+sshAuthSock)
	}

	// OpenSSH before 8.5 keeps stderr open in the background master: stop
	// reading shortly after ssh itself has exited.
	cmd.WaitDelay = 100 * time.Millisecond

	out, err := cmd.CombinedOutput()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return fmt.Errorf("failed to start ssh master: %q: %w: %q", cmd, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ensureMaster(endpoint *url.URL, params map[string]string, host, knownHostsFile string) (string, error) {
	sock, err := controlSock(endpoint, params)
	if err != nil {
		return "", err
	}

	if err := checkMaster(sock); err == nil {
		return sock, nil
	}

	// we can't safely remove this without introducing races with
	// clients attempting to spawn the master.
	lockfile, err := flock(sock + ".lock")
	if err != nil {
		return "", err
	}

	defer func() { _ = lockfile.Close() }()

	var spawned bool
	for range 100 {
		time.Sleep(10 * time.Millisecond)

		// always retry at least once after we've got the
		// lock, because another process could have taken it,
		// started the server and released it between our
		// checkMaster() and flock().
		if err := checkMaster(sock); err == nil {
			return sock, nil
		}

		if !spawned {
			spawned = true

			// add the private key to the agent if necessary
			if err := setupPrivateKey(params); err != nil {
				return "", fmt.Errorf("failed to set private key: %w", err)
			}

			_ = os.Remove(sock)
			if err := startMaster(endpoint, params, host, sock, knownHostsFile); err != nil {
				return "", err
			}
		}
	}
	return "", errors.New("ssh master failed to come up")
}

func dial(args []string) (*sftp.Client, error) {
	cmd := exec.Command("ssh", args...)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	// misleading name: Wait() still waits for the process to
	// exit, but then it puts a 2 seconds limit for grandchildren
	// processes to close the pipes etc... that otherwise would
	// block.  think of a proxycommand for example.
	cmd.WaitDelay = 2 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()

	client, err := sftp.NewClientPipe(stdout, stdin)
	if err != nil {
		// ssh should already be dead, but make sure it is
		// anyway.
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("ssh failed: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("ssh failed: %w", err)
	}

	return client, nil
}

func checkParamSupportForWindows(params map[string]string) error {
	for _, key := range []string{"ssh_auth_sock", "ssh_private_key", "ssh_private_key_ttl"} {
		if val := params[key]; val != "" {
			return fmt.Errorf("%q not supported on Windows", key)
		}
	}

	return nil
}

/* Must be public. Called externally from VSS integration. */
func Connect(endpoint *url.URL, params map[string]string) (*sftp.Client, error) {
	if endpoint == nil {
		return nil, errors.New("nil endpoint")
	}

	host := endpoint.Hostname()
	if host == "" {
		return nil, fmt.Errorf("missing hostname in endpoint: %q", endpoint.String())
	}

	knownHostsFile, err := setupKnownHosts(params)
	if err != nil {
		return nil, fmt.Errorf("failed to set up known_hosts: %w", err)
	}
	if knownHostsFile != "" {
		defer func() { _ = os.Remove(knownHostsFile) }()
	}

	args := sshArgs(endpoint, params, knownHostsFile)

	// don't use the ControlMaster on windows
	if runtime.GOOS == "windows" {
		if err := checkParamSupportForWindows(params); err != nil {
			return nil, err
		}

		args = append(args, "-s", "--", host, "sftp")

		return dial(args)
	}

	// ensure the master exists (idempotent) and get the control socket path.
	sock, err := ensureMaster(endpoint, params, host, knownHostsFile)
	if err != nil {
		return nil, err
	}

	// reuse the master
	args = append(args, "-S", sock, "-s", "--", host, "sftp")

	return dial(args)
}
