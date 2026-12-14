package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	ephemeralPrefix     = "suox-ephemeral-"
	DefaultEphemeralTTL = 30 * time.Minute
)

var (
	safeTagRe   = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	ephemeralRe = regexp.MustCompile(`(?:suox|tuu-sftp)-ephemeral-[a-zA-Z0-9_-]+-([0-9]{10,})$`)
)

// BuildEphemeralTag returns a deterministic, shell-safe comment tag embedding expiration unix timestamp.
func BuildEphemeralTag(taskID string, expiresAt time.Time) string {
	cleanID := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, taskID)
	return fmt.Sprintf("%s%s-%d", ephemeralPrefix, cleanID, expiresAt.UTC().Unix())
}

// FormatOpenSSHExpiryTime formats a UTC timestamp per sshd(8) AUTHORIZED_KEYS expiry-time spec (YYYYMMDDHHMMSSZ).
func FormatOpenSSHExpiryTime(expiresAt time.Time) string {
	return expiresAt.UTC().Format("20060102150405Z")
}

var openSSHVersionRe = regexp.MustCompile(`OpenSSH_(\d+)\.(\d+)`)

// ParseOpenSSHVersion extracts major.minor from an SSH server banner like
// "SSH-2.0-OpenSSH_7.4" or "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13".
func ParseOpenSSHVersion(serverBanner string) (major, minor int, ok bool) {
	m := openSSHVersionRe.FindStringSubmatch(serverBanner)
	if len(m) != 3 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

// FormatRestrictedAuthorizedKey produces an OpenSSH 7.7+ authorized_keys line with:
//   - restrict (disables port/X11/agent forwarding and PTY)
//   - expiry-time="<YYYYMMDDHHMMSSZ>" (server-enforced expiration even if client crashes/disconnects)
//   - command="..." (zero-backslash, zero-backtick, Fish/Bash/POSIX-safe guard that ONLY permits `rsync --server ...`)
func FormatRestrictedAuthorizedKey(pubKey ssh.PublicKey, tag string, expiresAt time.Time) (string, error) {
	return FormatRestrictedAuthorizedKeyForServer(pubKey, tag, expiresAt, "SSH-2.0-OpenSSH_8.0")
}

// FormatRestrictedAuthorizedKeyForServer adapts authorized_keys options to the
// remote sshd banner so older clusters (e.g. CentOS 7 OpenSSH 7.4, which rejects
// the OpenSSH 7.7+ expiry-time option) still accept the restricted rsync key.
func FormatRestrictedAuthorizedKeyForServer(pubKey ssh.PublicKey, tag string, expiresAt time.Time, serverBanner string) (string, error) {
	if !safeTagRe.MatchString(tag) {
		return "", fmt.Errorf("invalid ephemeral tag %q", tag)
	}
	pubBody := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pubKey)))
	expiry := FormatOpenSSHExpiryTime(expiresAt)

	// Zero backslashes, zero backticks, zero inner single quotes:
	// - Identically parsed by sh, bash, zsh, dash, AND fish login shells.
	// - `set -f` disables globbing; `exec $SSH_ORIGINAL_COMMAND` executes argv directly without shell re-parsing,
	//   blocking shell chaining (`;`, `|`, `&`, `$(...)`, backticks).
	guardCmd := `/bin/sh -c 'set -f; case "$SSH_ORIGINAL_COMMAND" in "rsync --server "*) exec $SSH_ORIGINAL_COMMAND ;; *) echo suox-denied >&2; exit 126 ;; esac'`
	// OpenSSH authorized_keys command="..." only requires escaping double quotes (and guardCmd has zero backslashes).
	escapedCmd := strings.ReplaceAll(guardCmd, `"`, `\"`)

	major, minor, isOpenSSH := ParseOpenSSHVersion(serverBanner)
	supportsExpiry := isOpenSSH && (major > 7 || (major == 7 && minor >= 7))
	supportsRestrict := !isOpenSSH || major > 7 || (major == 7 && minor >= 2)

	var opts []string
	if supportsRestrict {
		opts = append(opts, "restrict")
	} else {
		opts = append(opts, "no-port-forwarding", "no-X11-forwarding", "no-agent-forwarding", "no-pty")
	}
	if supportsExpiry {
		opts = append(opts, fmt.Sprintf(`expiry-time="%s"`, expiry))
	}
	opts = append(opts, fmt.Sprintf(`command="%s"`, escapedCmd))

	return fmt.Sprintf(`%s %s %s`, strings.Join(opts, ","), pubBody, tag), nil
}

// InstallEphemeralKey appends a restricted temporary authorized_keys line to $HOME/.ssh/authorized_keys.
func InstallEphemeralKey(ctx context.Context, client *ssh.Client, authorizedKeyLine string) error {
	return InstallEphemeralKeyAt(ctx, client, "", authorizedKeyLine)
}

// InstallEphemeralKeyAt appends a restricted temporary authorized_keys line to targetPath
// (or $HOME/.ssh/authorized_keys when targetPath is empty) via stdin.
func InstallEphemeralKeyAt(ctx context.Context, client *ssh.Client, targetPath, authorizedKeyLine string) error {
	unlock := lockAuthorizedKeys(client, targetPath)
	defer unlock()

	sess, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("new session for install key: %w", err)
	}
	defer sess.Close()

	var stderr bytes.Buffer
	cmd, stdin := installKeyCommand(targetPath, authorizedKeyLine)
	sess.Stdin = strings.NewReader(stdin)
	sess.Stderr = &stderr

	if err := runSessionWithContext(ctx, sess, cmd); err != nil {
		return fmt.Errorf("install ephemeral authorized_keys entry: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// installKeyCommand keeps the target path out of the command line: it travels over
// stdin so no login-shell quoting rule can alter or inject into it.
func installKeyCommand(targetPath, authorizedKeyLine string) (cmd string, stdin string) {
	keyLine := strings.TrimSpace(authorizedKeyLine) + "\n"
	if targetPath == "" {
		return `/bin/sh -c 'set -e; umask 077; mkdir -p "$HOME/.ssh"; chmod 700 "$HOME/.ssh"; touch "$HOME/.ssh/authorized_keys"; chmod 600 "$HOME/.ssh/authorized_keys"; test -w "$HOME/.ssh/authorized_keys"; cat >> "$HOME/.ssh/authorized_keys"'`, keyLine
	}
	return `/bin/sh -c 'set -e; umask 077; IFS= read -r ak; d=$(dirname "$ak"); mkdir -p "$d"; chmod 700 "$d"; touch "$ak"; chmod 600 "$ak"; test -w "$ak"; cat >> "$ak"'`, targetPath + "\n" + keyLine
}

// RemoveEphemeralKey atomically strips the exact ephemeral tag line from ~/.ssh/authorized_keys.
func RemoveEphemeralKey(ctx context.Context, client *ssh.Client, tag string) error {
	return RemoveEphemeralKeyAt(ctx, client, "", tag)
}

// RemoveEphemeralKeyAt atomically strips the exact ephemeral tag line from targetPath
// (or $HOME/.ssh/authorized_keys when targetPath is empty).
func RemoveEphemeralKeyAt(ctx context.Context, client *ssh.Client, targetPath, tag string) error {
	cmd, stdin, err := removeKeyCommand(targetPath, tag)
	if err != nil {
		return err
	}
	unlock := lockAuthorizedKeys(client, targetPath)
	defer unlock()

	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	if stdin != "" {
		sess.Stdin = strings.NewReader(stdin)
	}
	return runSessionWithContext(ctx, sess, cmd)
}

// removeKeyCommand matches the tag as a whole trailing field, so a tag that is a
// prefix of another task's tag can never strip that other task's live key.
func removeKeyCommand(targetPath, tag string) (cmd string, stdin string, err error) {
	if !safeTagRe.MatchString(tag) {
		return "", "", fmt.Errorf("refusing to remove invalid tag %q", tag)
	}
	const filter = `while IFS= read -r line || [ -n "$line" ]; do case "$line" in *" $1") ;; *) printf "%s\n" "$line" ;; esac; done`
	if targetPath == "" {
		return fmt.Sprintf(`/bin/sh -c 'set -e; ak="$HOME/.ssh/authorized_keys"; [ -f "$ak" ] || exit 0; umask 077; tmp="$ak.tuu-clean.$$"; %s < "$ak" > "$tmp"; chmod 600 "$tmp"; mv -f "$tmp" "$ak"' _ %s`, filter, tag), "", nil
	}
	return fmt.Sprintf(`/bin/sh -c 'set -e; IFS= read -r ak; [ -f "$ak" ] || exit 0; umask 077; tmp="$ak.tuu-clean.$$"; %s < "$ak" > "$tmp"; chmod 600 "$tmp"; mv -f "$tmp" "$ak"' _ %s`, filter, tag), targetPath + "\n", nil
}

// FilterExpiredEphemeralLines removes lines carrying an expired `suox-ephemeral-<id>-<expUnix>`
// (or legacy `tuu-sftp-ephemeral-<id>-<expUnix>`) tag.
func FilterExpiredEphemeralLines(content string, nowUnix int64) (string, int) {
	lines := strings.Split(content, "\n")
	kept := make([]string, 0, len(lines))
	removed := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if m := ephemeralRe.FindStringSubmatch(trimmed); len(m) == 2 {
			if exp, err := strconv.ParseInt(m[1], 10, 64); err == nil && exp <= nowUnix {
				removed++
				continue
			}
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n"), removed
}

// CleanupExpiredEphemeralKeys reads ~/.ssh/authorized_keys and removes any expired SuoX ephemeral keys
// left behind by previous crashes or network drops.
func CleanupExpiredEphemeralKeys(ctx context.Context, client *ssh.Client, nowUnix int64) error {
	unlock := lockAuthorizedKeys(client, "")
	defer unlock()

	readSess, err := client.NewSession()
	if err != nil {
		return err
	}
	var stdout bytes.Buffer
	readSess.Stdout = &stdout
	err = runSessionWithContext(ctx, readSess, `/bin/sh -c '[ -f "$HOME/.ssh/authorized_keys" ] && cat "$HOME/.ssh/authorized_keys" || true'`)
	_ = readSess.Close()
	if err != nil {
		return err
	}
	orig := stdout.String()
	if !strings.Contains(orig, ephemeralPrefix) {
		return nil
	}
	cleaned, removed := FilterExpiredEphemeralLines(orig, nowUnix)
	if removed == 0 {
		return nil
	}

	writeSess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer writeSess.Close()
	writeSess.Stdin = strings.NewReader(cleaned)
	return runSessionWithContext(ctx, writeSess, `/bin/sh -c 'set -e; umask 077; ak="$HOME/.ssh/authorized_keys"; tmp="$ak.tuu-gc.$$"; cat > "$tmp"; chmod 600 "$tmp"; mv -f "$tmp" "$ak"'`)
}

// ProbeAuthorizedKeysWritable checks whether ~/.ssh/authorized_keys is writable and PubkeyAuthentication is not explicitly disabled.
func ProbeAuthorizedKeysWritable(ctx context.Context, client *ssh.Client) (bool, string) {
	return ProbeAuthorizedKeysWritableAt(ctx, client, "")
}

// ProbeAuthorizedKeysWritableAt checks whether targetPath (or $HOME/.ssh/authorized_keys when empty) is writable.
func ProbeAuthorizedKeysWritableAt(ctx context.Context, client *ssh.Client, targetPath string) (bool, string) {
	sess, err := client.NewSession()
	if err != nil {
		return false, "ssh exec unavailable"
	}
	defer sess.Close()

	var stdout bytes.Buffer
	sess.Stdout = &stdout
	cmd, stdin := probeWritableCommand(targetPath)
	if stdin != "" {
		sess.Stdin = strings.NewReader(stdin)
	}
	if err := runSessionWithContext(ctx, sess, cmd); err != nil {
		return false, err.Error()
	}
	out := strings.TrimSpace(stdout.String())
	if out == "ok" {
		return true, ""
	}
	if out == "" {
		return false, "probe returned empty output"
	}
	return false, out
}

func probeWritableCommand(targetPath string) (cmd string, stdin string) {
	if targetPath == "" {
		return `/bin/sh -c 'if [ -r /etc/ssh/sshd_config ] && grep -Eiq "^[[:space:]]*PubkeyAuthentication[[:space:]]+no([[:space:]]|$)" /etc/ssh/sshd_config; then echo pubkey_disabled; exit 0; fi; if [ -f "$HOME/.ssh/authorized_keys" ]; then [ -w "$HOME/.ssh/authorized_keys" ] && echo ok || echo not_writable; elif [ -d "$HOME/.ssh" ]; then [ -w "$HOME/.ssh" ] && echo ok || echo not_writable; else [ -w "$HOME" ] && echo ok || echo not_writable; fi'`, ""
	}
	return `/bin/sh -c 'IFS= read -r ak; d=$(dirname "$ak"); if [ -f "$ak" ]; then [ -w "$ak" ] && echo ok || echo not_writable; elif [ -d "$d" ]; then [ -w "$d" ] && echo ok || echo not_writable; else echo not_writable; fi'`, targetPath + "\n"
}

// authorizedKeysLocks serializes authorized_keys read-modify-write cycles per
// remote account so concurrent tasks cannot drop each other's entries. Striping
// keeps the lock table bounded regardless of how many hosts are visited.
var authorizedKeysLocks [64]sync.Mutex

func lockAuthorizedKeys(client *ssh.Client, targetPath string) func() {
	key := client.RemoteAddr().String() + "\x00" + client.User() + "\x00" + targetPath
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	mu := &authorizedKeysLocks[h.Sum32()%uint32(len(authorizedKeysLocks))]
	mu.Lock()
	return mu.Unlock
}

func runSessionWithContext(ctx context.Context, sess *ssh.Session, cmd string) error {
	done := make(chan error, 1)
	go func() {
		done <- sess.Run(cmd)
	}()
	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		_ = sess.Close()
		return ctx.Err()
	case err := <-done:
		if errors.Is(err, context.Canceled) {
			return ctx.Err()
		}
		return err
	}
}
