package transfer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

const passwordMasterScript = `
set +x
set +a
unset password
umask 077
LC_ALL=C
export LC_ALL
dir=$(mktemp -d /tmp/.tuu-pw-XXXXXXXX) || exit 1
master= writer= watcher=
cleanup() {
    trap '' HUP INT TERM
    for pid in $watcher $master $writer; do kill "$pid" 2>/dev/null || :; done
    for pid in $watcher $master $writer; do wait "$pid" 2>/dev/null || :; done
    rm -rf -- "$dir"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
printf '%s\n' "$1" > "$dir/known_hosts" || exit 1
cat > "$dir/askpass" <<'ASKPASS' || exit 1
#!/bin/sh
[ -p "$TUU_PASSWORD_FIFO" ] || exit 1
exec 3< "$TUU_PASSWORD_FIFO"
rm -f -- "$TUU_PASSWORD_FIFO" || exit 1
printf '%s\n' TUU_ASKPASS_USED >&2 || exit 1
exec cat <&3
ASKPASS
chmod 700 "$dir/askpass" || exit 1
mkfifo -m 600 "$dir/password" || exit 1
IFS= read -r password || exit 1
(printf '%s\n' "$password" > "$dir/password") &
writer=$!
unset password

TUU_PASSWORD_FIFO="$dir/password" SSH_ASKPASS="$dir/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=:0 \
ssh -F /dev/null -T -M -N -S "$dir/control" -o ControlPersist=no \
    -o StrictHostKeyChecking=yes -o HostKeyAlias="$5" -o UserKnownHostsFile="$dir/known_hosts" \
    -o GlobalKnownHostsFile=/dev/null -o VerifyHostKeyDNS=no -o UpdateHostKeys=no -o CheckHostIP=no \
    -o PreferredAuthentications=password -o PubkeyAuthentication=no -o NumberOfPasswordPrompts=1 \
    -o BatchMode=no -o ClearAllForwardings=yes -o ForwardAgent=no -o ForwardX11=no \
    -o ConnectTimeout=8 -o ServerAliveInterval=10 -o ServerAliveCountMax=2 \
    -p "$2" -l "$3" -- "$4" </dev/null >/dev/null &
master=$!

# A channel EOF on cancel, shutdown, or disconnect stops the master even if
# the application cannot open another exec channel to send a cleanup command.
exec 3<&0
owner=$$
(IFS= read -r lifetime <&3; kill -TERM "$owner" 2>/dev/null) &
watcher=$!
exec 3<&-

attempt=0
while ! ssh -F /dev/null -S "$dir/control" -O check -- "$5" >/dev/null 2>&1; do
    kill -0 "$master" 2>/dev/null || exit 1
    attempt=$((attempt + 1))
    [ "$attempt" -lt 50 ] || exit 1
    sleep 0.2
done
kill "$writer" 2>/dev/null || :
wait "$writer" 2>/dev/null || :
writer=
rm -f -- "$dir/password" "$dir/askpass"
printf '%s\n' "$dir"
wait "$master"
`

var passwordMasterDir = regexp.MustCompile(`^/tmp/\.tuu-pw-[a-zA-Z0-9]{8}$`)
var errPasswordHostKey = errors.New("password S2S SSH host key verification failed")
var errPasswordSSHConnect = errors.New("could not connect to the peer over password SSH")

func passwordMasterCommand(site store.Site, pinnedKey ssh.PublicKey, dialHost string) string {
	// The private known_hosts entry pins exactly the verified key from the
	// connected peer. The alias is independent of host syntax and port.
	return "/bin/sh -c " + vfs.ShellQuote(passwordMasterScript) + " _ " +
		vfs.ShellQuote(sshpool.FormatKnownHostLine(s2sPeerAlias, 22, pinnedKey)) + " " +
		strconv.Itoa(site.Port) + " " + vfs.ShellQuote(site.Username) + " " + vfs.ShellQuote(dialHost) + " " + s2sPeerAlias
}

// Keep only the diagnosis. Server-supplied banners and stderr do not reach logs or persisted errors.
type passwordSSHDiagnostics struct {
	tail        []byte
	hostKeyFail bool
	dnsFail     bool
	connectFail bool
	askpassUsed bool
}

func (d *passwordSSHDiagnostics) Write(p []byte) (int, error) {
	d.tail = append(d.tail, p...)
	d.hostKeyFail = d.hostKeyFail ||
		bytes.Contains(d.tail, []byte("Host key verification failed")) ||
		bytes.Contains(d.tail, []byte("REMOTE HOST IDENTIFICATION HAS CHANGED")) ||
		bytes.Contains(d.tail, []byte("no matching host key type found"))
	d.dnsFail = d.dnsFail || bytes.Contains(d.tail, []byte(sshDNSError))
	d.connectFail = d.connectFail ||
		bytes.Contains(d.tail, []byte("Connection refused")) ||
		bytes.Contains(d.tail, []byte("Connection timed out")) ||
		bytes.Contains(d.tail, []byte("No route to host")) ||
		bytes.Contains(d.tail, []byte("Network is unreachable"))
	d.askpassUsed = d.askpassUsed || bytes.Contains(d.tail, []byte("TUU_ASKPASS_USED"))
	if len(d.tail) > 64 {
		d.tail = append(d.tail[:0], d.tail[len(d.tail)-64:]...)
	}
	return len(p), nil
}

type passwordS2SSession struct {
	mode        store.RouteMode
	client      *ssh.Client
	ownedClient *ssh.Client
	master      *ssh.Session
	input       io.WriteCloser
	done        chan struct{}
	dir         string
	dialHost    string
	once        sync.Once
}

func openPasswordS2SWithPool(
	ctx context.Context,
	mode store.RouteMode,
	pool *sshpool.Pool,
	initiator, peer *sshpool.ManagedSession,
	password, recentHost string,
) (*passwordS2SSession, error) {
	var owned *ssh.Client
	effInitiator := initiator
	if pool != nil && initiator != nil {
		if dedicated, err := pool.DialDedicated(ctx, initiator.Site, ""); err == nil {
			owned = dedicated
			cloned := *initiator
			cloned.Client = dedicated
			effInitiator = &cloned
		} else {
			var hostKeyErr *sshpool.HostKeyError
			if errors.As(err, &hostKeyErr) {
				return nil, err
			}
		}
	}
	sess, err := openPasswordS2S(ctx, mode, effInitiator, peer, password, recentHost)
	if err != nil {
		if owned != nil {
			_ = owned.Close()
		}
		return nil, err
	}
	sess.ownedClient = owned
	return sess, nil
}

func openPasswordS2S(ctx context.Context, mode store.RouteMode, initiator, peer *sshpool.ManagedSession, password, recentHost string) (*passwordS2SSession, error) {
	if peer.HostPublicKey == nil || password == "" || len(password) > 1023 || strings.ContainsAny(password, "\r\n\x00") {
		return nil, errors.New("password S2S requires a verified host key and a supported saved password")
	}
	host := peer.Site.Host
	if !isS2SHostname(host) {
		return openPasswordS2SAt(ctx, mode, initiator, peer, password, host)
	}
	if recentHost != "" {
		session, err := openPasswordS2SAt(ctx, mode, initiator, peer, password, recentHost)
		if !errors.Is(err, errS2SRemoteDNS) && !errors.Is(err, errPasswordSSHConnect) {
			return session, err
		}
		// Only retry a cached address after a diagnosed failure before askpass.
		// For a failed cached hostname, its SSH error already established DNS failure.
		if recentHost == host && !errors.Is(err, errS2SRemoteDNS) {
			return nil, err
		}
	}
	// A stale numeric address needs normal hostname and DNS negotiation again.
	if recentHost != host {
		if _, failed := remoteS2SDNS(ctx, initiator.Client, host); !failed {
			session, err := openPasswordS2SAt(ctx, mode, initiator, peer, password, host)
			if !errors.Is(err, errS2SRemoteDNS) {
				return session, err
			}
		}
	}
	ip := resolveS2SPeerIP(ctx, initiator, peer)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ip.IsValid() {
		return nil, fmt.Errorf("%w and no reachable IP was found", errS2SRemoteDNS)
	}
	return openPasswordS2SAt(ctx, mode, initiator, peer, password, ip.String())
}

func openPasswordS2SAt(ctx context.Context, mode store.RouteMode, initiator, peer *sshpool.ManagedSession, password, dialHost string) (*passwordS2SSession, error) {
	setupCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	sess, err := openS2SExec(setupCtx, initiator.Client)
	if err != nil {
		return nil, fmt.Errorf("open password S2S SSH channel: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	input, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	s := &passwordS2SSession{mode: mode, client: initiator.Client, master: sess, input: input, done: make(chan struct{}), dialHost: dialHost}
	diagnostics := &passwordSSHDiagnostics{}
	sess.Stderr = diagnostics
	ready := make(chan string, 1)
	payload := make([]byte, len(password)+1)
	copy(payload, password)
	payload[len(payload)-1] = '\n'
	go func() {
		defer close(s.done)
		defer close(ready)
		defer clear(payload)
		if setupCtx.Err() != nil || sess.Start(passwordMasterCommand(peer.Site, peer.HostPublicKey, dialHost)) != nil {
			return
		}
		_, err := input.Write(payload)
		clear(payload)
		if err == nil {
			reader := bufio.NewReader(stdout)
			line, err := reader.ReadSlice('\n')
			if err == nil {
				dir := strings.TrimSuffix(string(line), "\n")
				if passwordMasterDir.MatchString(dir) {
					ready <- dir
				}
			}
			_, _ = io.Copy(io.Discard, reader)
		}
		_ = sess.Wait()
	}()
	select {
	case <-setupCtx.Done():
		_ = s.Close()
		return nil, setupCtx.Err()
	case dir := <-ready:
		if dir == "" {
			_ = s.Close()
			if diagnostics.hostKeyFail {
				return nil, errPasswordHostKey
			}
			if diagnostics.dnsFail && !diagnostics.askpassUsed {
				return nil, errS2SRemoteDNS
			}
			if diagnostics.connectFail && !diagnostics.askpassUsed {
				return nil, errPasswordSSHConnect
			}
			return nil, errors.New("password S2S authentication or SSH connection sharing failed")
		}
		s.dir = dir
		return s, nil
	}
}

func (s *passwordS2SSession) Mode() store.RouteMode { return s.mode }

func (s *passwordS2SSession) TransferFile(ctx context.Context, item store.TransferItem, stage, partial string, progress func(RsyncProgress)) error {
	return transferRemoteRsync(ctx, s.client, s.client, RsyncCommandSpec{
		Mode:            s.mode,
		ControlPath:     s.dir + "/control",
		PartialDirName:  partial,
		SrcPath:         item.SrcPath,
		StageDstPath:    stage,
		VerifyWithRsync: item.SourceSampleHash == rsyncSourceSnapshot,
	}, progress)
}

func (s *passwordS2SSession) Close() error {
	s.once.Do(func() {
		_ = s.input.Close()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-s.done:
		case <-timer.C:
		}
		_ = s.master.Close()
		if s.ownedClient != nil {
			_ = s.ownedClient.Close()
		}
	})
	return nil
}
