package auth

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestFormatRestrictedAuthorizedKeyAndExpiryUTC(t *testing.T) {
	exp := time.Date(2026, 12, 6, 14, 30, 0, 0, time.UTC)
	tag := BuildEphemeralTag("task-abc-123", exp)
	ag, err := NewEphemeralAgent(tag)
	if err != nil {
		t.Fatalf("new ephemeral agent: %v", err)
	}
	defer ag.Destroy()

	line, err := FormatRestrictedAuthorizedKey(ag.PublicKey(), tag, exp)
	if err != nil {
		t.Fatalf("format authorized key: %v", err)
	}

	if !strings.HasPrefix(line, `restrict,expiry-time="20261206143000Z",command="`) {
		t.Fatalf("unexpected restricted authorized_keys prefix: %s", line)
	}
	if !strings.Contains(line, "rsync --server ") {
		t.Fatalf("expected rsync --server guard in command option: %s", line)
	}
	if !strings.HasSuffix(line, " "+tag) {
		t.Fatalf("expected line to end with tag %q: %s", tag, line)
	}
}

func TestFilterExpiredEphemeralLines(t *testing.T) {
	now := int64(1800000000)
	content := strings.Join([]string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIUserRegularKey user@laptop",
		`restrict,expiry-time="20260101000000Z",command="sh -c ..." ssh-ed25519 AAAAC3OldKey suox-ephemeral-t1-1799990000`,
		`restrict,expiry-time="20260101000000Z",command="sh -c ..." ssh-ed25519 AAAAC3LegacyOld tuu-sftp-ephemeral-leg-1799990000`,
		`restrict,expiry-time="20280101000000Z",command="sh -c ..." ssh-ed25519 AAAAC3LiveKey suox-ephemeral-t2-1800005000`,
		"",
	}, "\n")

	cleaned, removed := FilterExpiredEphemeralLines(content, now)
	if removed != 2 {
		t.Fatalf("expected 2 expired lines removed, got %d", removed)
	}
	if strings.Contains(cleaned, "suox-ephemeral-t1-1799990000") || strings.Contains(cleaned, "tuu-sftp-ephemeral-leg-1799990000") {
		t.Fatalf("expired ephemeral key was not removed")
	}
	if !strings.Contains(cleaned, "user@laptop") {
		t.Fatalf("regular user key was wrongly removed")
	}
	if !strings.Contains(cleaned, "suox-ephemeral-t2-1800005000") {
		t.Fatalf("non-expired active ephemeral key was wrongly removed")
	}
}

func TestEphemeralAgentIsolationAndDestroy(t *testing.T) {
	ag, err := NewEphemeralAgent("suox-ephemeral-iso-1800000000")
	if err != nil {
		t.Fatalf("new agent: %v", err)
	}
	keys, err := ag.Agent().List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("expected exactly 1 key in isolated agent, err=%v len=%d", err, len(keys))
	}
	ag.Destroy()
	keysAfter, err := ag.Agent().List()
	if err != nil || len(keysAfter) != 0 {
		t.Fatalf("expected 0 keys after Destroy, err=%v len=%d", err, len(keysAfter))
	}
}

// TestForcedCommandGuardUnderBashShAndFish verifies that the OpenSSH authorized_keys
// command="..." option parses with ZERO syntax errors under sh, bash, AND fish login shells,
// permits `rsync --server ...`, and rejects arbitrary commands / shell chaining.
func TestForcedCommandGuardUnderBashShAndFish(t *testing.T) {
	exp := time.Now().UTC().Add(10 * time.Minute)
	tag := BuildEphemeralTag("shellcheck", exp)
	ag, err := NewEphemeralAgent(tag)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Destroy()

	line, err := FormatRestrictedAuthorizedKey(ag.PublicKey(), tag, exp)
	if err != nil {
		t.Fatal(err)
	}

	// Extract command="..." value and unescape `\"` -> `"` exactly like OpenSSH auth-options.c.
	const marker = `command="`
	idx := strings.Index(line, marker)
	if idx < 0 {
		t.Fatalf("command option missing in %q", line)
	}
	rest := line[idx+len(marker):]
	var unescaped strings.Builder
	for i := 0; i < len(rest); i++ {
		if rest[i] == '\\' && i+1 < len(rest) && rest[i+1] == '"' {
			unescaped.WriteByte('"')
			i++
			continue
		}
		if rest[i] == '"' {
			break
		}
		unescaped.WriteByte(rest[i])
	}
	forcedCmd := unescaped.String()

	shells := []string{"sh", "bash", "fish"}
	for _, shName := range shells {
		shBin, err := exec.LookPath(shName)
		if err != nil {
			continue
		}
		t.Run(shName+"_rejects_arbitrary_cmd", func(t *testing.T) {
			cmd := exec.Command(shBin, "-c", forcedCmd)
			cmd.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND=id")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("%s unexpectedly permitted `id`: %s", shName, string(out))
			}
			if !strings.Contains(string(out), "suox-denied") {
				t.Fatalf("%s failed with unexpected error (possible quote syntax error): %v, out=%q", shName, err, string(out))
			}
		})

		t.Run(shName+"_blocks_semicolon_injection", func(t *testing.T) {
			if _, err := exec.LookPath("rsync"); err != nil {
				t.Skip("rsync not installed")
			}
			// Even with `; echo PWNED`, `set -f; exec $SSH_ORIGINAL_COMMAND` passes `;` as literal argv to rsync, NEVER running echo!
			cmd := exec.Command(shBin, "-c", forcedCmd)
			cmd.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND=rsync --server --version ; echo PWNED_SHOULD_NOT_RUN")
			out, _ := cmd.CombinedOutput()
			if strings.Contains(string(out), "PWNED_SHOULD_NOT_RUN") {
				t.Fatalf("%s executed injected command! out=%q", shName, string(out))
			}
		})

		t.Run(shName+"_allows_rsync_server_prefix", func(t *testing.T) {
			if _, err := exec.LookPath("rsync"); err != nil {
				t.Skip("rsync not installed")
			}
			cmd := exec.Command(shBin, "-c", forcedCmd)
			cmd.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND=rsync --server --version")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s failed on valid rsync --server command: %v, out=%q", shName, err, string(out))
			}
			if !strings.Contains(string(out), "rsync") {
				t.Fatalf("unexpected rsync output under %s: %q", shName, string(out))
			}
		})
	}
}

func TestFormatRestrictedAuthorizedKeyAdaptsToServerBanner(t *testing.T) {
	exp := time.Date(2026, 12, 6, 14, 30, 0, 0, time.UTC)
	tag := BuildEphemeralTag("banner-test", exp)
	ag, err := NewEphemeralAgent(tag)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Destroy()

	// CentOS 7 OpenSSH 7.4 must omit expiry-time (added in 7.7) while keeping restrict + command.
	line74, err := FormatRestrictedAuthorizedKeyForServer(ag.PublicKey(), tag, exp, "SSH-2.0-OpenSSH_7.4")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(line74, "expiry-time=") {
		t.Fatalf("OpenSSH 7.4 line must omit expiry-time: %s", line74)
	}
	if !strings.HasPrefix(line74, `restrict,command="`) {
		t.Fatalf("OpenSSH 7.4 line must keep restrict + command: %s", line74)
	}

	// OpenSSH 6.6 must expand restrict to legacy no-* options.
	line66, err := FormatRestrictedAuthorizedKeyForServer(ag.PublicKey(), tag, exp, "SSH-2.0-OpenSSH_6.6.1p1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(line66, "restrict") || strings.Contains(line66, "expiry-time=") {
		t.Fatalf("OpenSSH 6.6 line must not use restrict or expiry-time: %s", line66)
	}
	if !strings.HasPrefix(line66, `no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty,command="`) {
		t.Fatalf("unexpected OpenSSH 6.6 options: %s", line66)
	}

	// Modern OpenSSH 8.9 keeps full restrict + expiry-time + command.
	line89, err := FormatRestrictedAuthorizedKeyForServer(ag.PublicKey(), tag, exp, "SSH-2.0-OpenSSH_8.9p1 Ubuntu")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line89, `restrict,expiry-time="20261206143000Z",command="`) {
		t.Fatalf("OpenSSH 8.9 line should keep expiry-time: %s", line89)
	}
}
