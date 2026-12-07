package auth

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runViaLoginShell reproduces what sshd does with an exec request: the user's
// login shell parses the whole command line, so quoting must survive every shell.
func runViaLoginShell(t *testing.T, shell, cmd, stdin, workDir string) (string, error) {
	t.Helper()
	c := exec.Command(shell, "-c", cmd)
	c.Dir = workDir
	c.Stdin = strings.NewReader(stdin)
	out, err := c.CombinedOutput()
	return string(out), err
}

func availableShells(t *testing.T) []string {
	t.Helper()
	var shells []string
	for _, name := range []string{"sh", "bash", "dash", "fish", "zsh"} {
		if p, err := exec.LookPath(name); err == nil {
			shells = append(shells, p)
		}
	}
	if len(shells) == 0 {
		t.Skip("no POSIX shell available")
	}
	return shells
}

const hostileDirName = `odd $HOME;touch PWNED; 'quote" dir`

func TestInstallKeyCommandSurvivesHostilePathUnderEveryShell(t *testing.T) {
	for _, shell := range availableShells(t) {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			tmp := t.TempDir()
			targetPath := filepath.Join(tmp, hostileDirName, "authorized_keys")
			cmd, stdin := installKeyCommand(targetPath, "ssh-ed25519 AAAAExampleKey tuu-sftp-ephemeral-t1-1800000000")
			out, err := runViaLoginShell(t, shell, cmd, stdin, tmp)
			if err != nil {
				t.Fatalf("install failed under %s: %v, out=%q", shell, err, out)
			}
			data, err := os.ReadFile(targetPath)
			if err != nil {
				t.Fatalf("authorized_keys not created at hostile path: %v", err)
			}
			if string(data) != "ssh-ed25519 AAAAExampleKey tuu-sftp-ephemeral-t1-1800000000\n" {
				t.Fatalf("unexpected authorized_keys content: %q", data)
			}
			if info, err := os.Stat(targetPath); err == nil && info.Mode().Perm() != 0o600 {
				t.Fatalf("authorized_keys perms = %o, want 600", info.Mode().Perm())
			}
			if _, err := os.Stat(filepath.Join(tmp, "PWNED")); err == nil {
				t.Fatal("path injection executed a command")
			}
		})
	}
}

func TestRemoveKeyCommandStripsOnlyTheExactTag(t *testing.T) {
	const (
		regular = "ssh-ed25519 AAAAUserKey user@laptop"
		target  = "ssh-ed25519 AAAATarget tuu-sftp-ephemeral-t1-1800000000"
		longer  = "ssh-ed25519 AAAALonger tuu-sftp-ephemeral-t1-18000000001"
		last    = "ssh-ed25519 AAAALast user@no-trailing-newline"
	)
	for _, shell := range availableShells(t) {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			tmp := t.TempDir()
			targetPath := filepath.Join(tmp, hostileDirName, "authorized_keys")
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
				t.Fatal(err)
			}
			// Deliberately no trailing newline on the last line.
			content := regular + "\n" + target + "\n" + longer + "\n" + last
			if err := os.WriteFile(targetPath, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd, stdin, err := removeKeyCommand(targetPath, "tuu-sftp-ephemeral-t1-1800000000")
			if err != nil {
				t.Fatal(err)
			}
			out, err := runViaLoginShell(t, shell, cmd, stdin, tmp)
			if err != nil {
				t.Fatalf("remove failed under %s: %v, out=%q", shell, err, out)
			}
			data, err := os.ReadFile(targetPath)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if strings.Contains(got, "AAAATarget") {
				t.Fatalf("target key survived: %q", got)
			}
			for _, want := range []string{regular, longer, last} {
				if !strings.Contains(got, want) {
					t.Fatalf("unrelated key lost: %q (want %q)", got, want)
				}
			}
		})
	}
}

func TestRemoveKeyCommandRejectsUnsafeTag(t *testing.T) {
	if _, _, err := removeKeyCommand("", `tag"; touch PWNED; "`); err == nil {
		t.Fatal("expected unsafe tag to be rejected")
	}
}

func TestProbeWritableCommandSurvivesHostilePathUnderEveryShell(t *testing.T) {
	for _, shell := range availableShells(t) {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			tmp := t.TempDir()
			targetPath := filepath.Join(tmp, hostileDirName, "authorized_keys")
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(targetPath, []byte("ssh-ed25519 AAAA user@host\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd, stdin := probeWritableCommand(targetPath)
			out, err := runViaLoginShell(t, shell, cmd, stdin, tmp)
			if err != nil {
				t.Fatalf("probe failed under %s: %v, out=%q", shell, err, out)
			}
			if strings.TrimSpace(out) != "ok" {
				t.Fatalf("probe output = %q, want ok", out)
			}
		})
	}
}
