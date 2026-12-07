package transfer

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	sshpool "tuu-sftp/internal/core/ssh"
	"tuu-sftp/internal/core/vfs"
)

var errS2SRemoteDNS = errors.New("direct SSH initiator could not resolve the peer hostname")

const sshDNSError = "Could not resolve hostname "
const remoteDNSFailure = "TUU_DNS_LOOKUP_FAILED"
const s2sPeerAlias = "tuu-sftp-peer"

func isS2SHostname(host string) bool {
	_, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return host != "" && err != nil
}

// The initiator's system lookup determines whether DNS is broken. The same
// lookup on the peer gives an alternate view if the desktop's proxy DNS uses
// synthetic addresses that the initiator cannot reach.
func remoteS2SDNS(ctx context.Context, client *ssh.Client, host string) (ips []netip.Addr, failed bool) {
	if !isS2SHostname(host) {
		return nil, false
	}
	script := `h=` + vfs.ShellQuote(host) + `
command -v getent >/dev/null 2>&1 || exit 1
if command -v timeout >/dev/null 2>&1; then
    timeout 3 getent ahosts "$h"
else
    getent ahosts "$h"
fi
case $? in
    2|124) printf '%s\n' ` + remoteDNSFailure + ` ;;
esac
`
	output, err := runS2SProbe(ctx, client, script)
	if err != nil {
		return nil, false
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == remoteDNSFailure {
			failed = true
		} else if ip, err := netip.ParseAddr(fields[0]); err == nil {
			ips = append(ips, ip)
		}
	}
	return ips, failed && len(ips) == 0
}

func resolveS2SPeerIP(ctx context.Context, initiator, peer *sshpool.ManagedSession) netip.Addr {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	local := make(chan []netip.Addr, 1)
	remote := make(chan []netip.Addr, 1)
	go func() {
		lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		ips, _ := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", peer.Site.Host)
		local <- ips
	}()
	go func() {
		ips, _ := remoteS2SDNS(ctx, peer.Client, peer.Site.Host)
		remote <- ips
	}()
	desktopIPs, peerIPs := <-local, <-remote
	port := peer.Site.Port
	if port <= 0 {
		port = 22
	}
	return selectS2SPeerIP(desktopIPs, peerIPs, func(addresses []string) map[string]bool {
		return probeS2STCP(ctx, initiator.Client, addresses, port)
	})
}

func selectS2SPeerIP(desktopIPs, peerIPs []netip.Addr, probe func([]string) map[string]bool) netip.Addr {
	// The peer's view is generally usable from the initiator. Keep desktop
	// answers as a separate attempt since desktop proxies can return fake IPs.
	seen := make(map[string]bool)
	for _, answers := range [][]netip.Addr{peerIPs, desktopIPs} {
		var candidates []string
		for _, ip := range answers {
			ip = ip.Unmap()
			if (!ip.IsGlobalUnicast() && !ip.IsLoopback()) || ip.Zone() != "" || seen[ip.String()] {
				continue
			}
			addr := ip.String()
			candidates = append(candidates, addr)
			seen[addr] = true
			if len(candidates) == 3 {
				break
			}
		}
		if len(candidates) == 0 {
			continue
		}
		reachable := probe(candidates)
		for _, addr := range candidates {
			if reachable[addr] {
				return netip.MustParseAddr(addr)
			}
		}
	}
	return netip.Addr{}
}

// Check addresses in one SSH exec channel, with parallel TCP checks on the
// initiator. A proxy-only IP can time out without delaying the other checks.
func probeS2STCP(ctx context.Context, client *ssh.Client, hosts []string, port int) map[string]bool {
	if len(hosts) == 0 || ctx.Err() != nil {
		return nil
	}
	const check = `
tcp_check() {
    if command -v timeout >/dev/null 2>&1 && command -v bash >/dev/null 2>&1; then
        timeout 3 bash -c 'exec 3<>"/dev/tcp/$1/$2"' _ "$1" "$2"
    elif command -v python3 >/dev/null 2>&1; then
        python3 -c 'import socket,sys; socket.create_connection((sys.argv[1], int(sys.argv[2])), 3).close()' "$1" "$2"
    elif command -v nc >/dev/null 2>&1; then
        nc -z -w 3 -- "$1" "$2"
    else
        return 1
    fi
}
for h in`
	var script strings.Builder
	script.WriteString(check)
	for _, host := range hosts {
		script.WriteByte(' ')
		script.WriteString(vfs.ShellQuote(host))
	}
	script.WriteString("; do\n    (tcp_check \"$h\" " + strconv.Itoa(port) + " >/dev/null 2>&1 && printf '%s\\n' \"$h\") &\ndone\nwait\n")
	out, err := runS2SProbe(ctx, client, script.String())
	if ctx.Err() != nil || (err != nil && !errors.Is(err, context.DeadlineExceeded)) {
		return nil
	}
	if err != nil {
		// The remote script reports each success immediately. Another address
		// may still be timing out. Only consume complete lines in this case.
		out = out[:strings.LastIndexByte(out, '\n')+1]
	}
	reachable := make(map[string]bool)
	for _, host := range strings.Split(strings.TrimSpace(out), "\n") {
		reachable[host] = true
	}
	return reachable
}

func openS2SExec(ctx context.Context, client *ssh.Client) (*ssh.Session, error) {
	type sessionResult struct {
		session *ssh.Session
		err     error
	}
	opened := make(chan sessionResult)
	go func() {
		session, err := client.NewSession()
		select {
		case opened <- sessionResult{session, err}:
		case <-ctx.Done():
			if session != nil {
				_ = session.Close()
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-opened:
		return result.session, result.err
	}
}

func runS2SProbe(ctx context.Context, client *ssh.Client, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	sess, err := openS2SExec(ctx, client)
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var output s2sProbeOutput
	sess.Stdout = &output
	sess.Stdin = strings.NewReader(script)
	done := make(chan error, 1)
	go func() { done <- sess.Run("/bin/sh -s") }()
	select {
	case <-ctx.Done():
		return output.String(), ctx.Err()
	case err := <-done:
		return output.String(), err
	}
}

type s2sProbeOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (p *s2sProbeOutput) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buf.Write(data)
}

func (p *s2sProbeOutput) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buf.String()
}
