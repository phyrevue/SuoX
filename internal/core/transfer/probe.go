package transfer

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"tuu-sftp/internal/core/auth"
	sshpool "tuu-sftp/internal/core/ssh"
	"tuu-sftp/internal/core/store"
)

// S2SEndpointCaps captures all prerequisites needed to evaluate S2S eligibility without side effects.
type S2SEndpointCaps struct {
	SiteID              string
	Host                string
	Port                int
	ExecSupported       bool
	RsyncAvailable      bool
	RemoteHashCmd       string
	AllowEphemeralKey   bool
	HasHostPublicKey    bool
	AuthKeysWritable    bool
	AuthKeysProbeReason string
}

type S2SRouteDecision struct {
	RouteMode  store.RouteMode
	Reason     string
	PushReason string
	PullReason string
}

// EvaluateS2SRoute applies the exact §3.3 per-direction eligibility rules.
// `probeTCP(fromSiteID, targetHost, targetPort)` is invoked lazily ONLY when a direction passes all static checks.
func EvaluateS2SRoute(
	kind store.TaskKind,
	src, dst S2SEndpointCaps,
	probeTCP func(fromSiteID, targetHost string, targetPort int) bool,
) S2SRouteDecision {
	// Step 1: Common prerequisites, with extra remote verification for moves.
	if !src.ExecSupported || !dst.ExecSupported {
		return S2SRouteDecision{RouteMode: store.RouteRelay, Reason: "SFTP-only or SSH Exec disabled on at least one host"}
	}
	if !src.RsyncAvailable || !dst.RsyncAvailable {
		return S2SRouteDecision{RouteMode: store.RouteRelay, Reason: "rsync missing on at least one host"}
	}
	if kind != store.TaskCopy && (src.RemoteHashCmd == "" || dst.RemoteHashCmd == "") {
		return S2SRouteDecision{RouteMode: store.RouteRelay, Reason: "remote full SHA-256 tool unavailable on at least one host (would require local SFTP readback)"}
	}

	// Step 2a: Evaluate Push (A connects to B; ephemeral key installed on B).
	pushReason := ""
	switch {
	case !dst.AllowEphemeralKey:
		pushReason = "destination site has allow_s2s_ephemeral_key disabled"
	case !dst.HasHostPublicKey:
		pushReason = "destination verified host public key unavailable"
	case !dst.AuthKeysWritable:
		pushReason = fmt.Sprintf("destination authorized_keys/pubkey unavailable (%s)", dst.AuthKeysProbeReason)
	case probeTCP == nil || !probeTCP(src.SiteID, dst.Host, dst.Port):
		pushReason = fmt.Sprintf("source %s cannot reach destination %s:%d", src.Host, dst.Host, dst.Port)
	default:
		return S2SRouteDecision{
			RouteMode: store.RouteS2SPush,
			Reason:    fmt.Sprintf("S2S Push ready (%s -> %s:%d)", src.Host, dst.Host, dst.Port),
		}
	}

	// Step 2b: Push ineligible -> independently evaluate Pull (B connects to A; ephemeral key installed on A).
	pullReason := ""
	switch {
	case !src.AllowEphemeralKey:
		pullReason = "source site has allow_s2s_ephemeral_key disabled"
	case !src.HasHostPublicKey:
		pullReason = "source verified host public key unavailable"
	case !src.AuthKeysWritable:
		pullReason = fmt.Sprintf("source authorized_keys/pubkey unavailable (%s)", src.AuthKeysProbeReason)
	case probeTCP == nil || !probeTCP(dst.SiteID, src.Host, src.Port):
		pullReason = fmt.Sprintf("destination %s cannot reach source %s:%d", dst.Host, src.Host, src.Port)
	default:
		return S2SRouteDecision{
			RouteMode:  store.RouteS2SPull,
			Reason:     fmt.Sprintf("S2S Pull ready (%s <- %s:%d; Push unavailable: %s)", dst.Host, src.Host, src.Port, pushReason),
			PushReason: pushReason,
		}
	}

	return S2SRouteDecision{
		RouteMode:  store.RouteRelay,
		Reason:     fmt.Sprintf("fallback to local streaming relay (Push: %s; Pull: %s)", pushReason, pullReason),
		PushReason: pushReason,
		PullReason: pullReason,
	}
}

type cachedProbe struct {
	decision  S2SRouteDecision
	expiresAt time.Time
	srcClient *ssh.Client
	dstClient *ssh.Client
}

type S2SProber struct {
	mu    sync.Mutex
	cache map[string]cachedProbe
	ttl   time.Duration
}

func NewS2SProber() *S2SProber {
	return &S2SProber{
		cache: make(map[string]cachedProbe),
		ttl:   60 * time.Second,
	}
}

func (p *S2SProber) InvalidateAll() {
	p.mu.Lock()
	p.cache = make(map[string]cachedProbe)
	p.mu.Unlock()
}

// Probe inspects live ManagedSessions A and B with caching and 3s TCP connectivity tests.
func (p *S2SProber) Probe(ctx context.Context, kind store.TaskKind, srcSess, dstSess *sshpool.ManagedSession) S2SRouteDecision {
	return p.ProbeWithAuthKeys(ctx, kind, srcSess, dstSess, "", "")
}

// ProbeWithAuthKeys allows overriding authorized_keys paths for isolated sshd integration tests.
func (p *S2SProber) ProbeWithAuthKeys(ctx context.Context, kind store.TaskKind, srcSess, dstSess *sshpool.ManagedSession, srcAuthKeys, dstAuthKeys string) S2SRouteDecision {
	key := fmt.Sprintf("%s:%s->%s:%v:%v:%s:%s", kind, srcSess.Site.ID, dstSess.Site.ID, srcSess.Site.AllowS2SEphemeralKey, dstSess.Site.AllowS2SEphemeralKey, srcAuthKeys, dstAuthKeys)
	p.mu.Lock()
	if c, ok := p.cache[key]; ok && c.srcClient == srcSess.Client && c.dstClient == dstSess.Client && time.Now().Before(c.expiresAt) {
		p.mu.Unlock()
		return c.decision
	}
	p.mu.Unlock()

	srcReady := make(chan S2SEndpointCaps, 1)
	go func() { srcReady <- buildLiveCaps(ctx, srcSess, srcAuthKeys) }()
	dstCaps := buildLiveCaps(ctx, dstSess, dstAuthKeys)
	srcCaps := <-srcReady

	decision := EvaluateS2SRoute(kind, srcCaps, dstCaps, func(fromSiteID, targetHost string, targetPort int) bool {
		from, peer := srcSess, dstSess
		if fromSiteID != srcSess.Site.ID {
			from, peer = dstSess, srcSess
		}
		if probeRemoteTCP(ctx, from.Client, targetHost, targetPort) {
			return true
		}
		_, failed := remoteS2SDNS(ctx, from.Client, targetHost)
		return failed && resolveS2SPeerIP(ctx, from, peer).IsValid()
	})

	if ctx.Err() == nil {
		p.mu.Lock()
		p.cache[key] = cachedProbe{decision: decision, expiresAt: time.Now().Add(p.ttl), srcClient: srcSess.Client, dstClient: dstSess.Client}
		p.mu.Unlock()
	}
	return decision
}

func buildLiveCaps(ctx context.Context, sess *sshpool.ManagedSession, authKeysPath string) S2SEndpointCaps {
	port := sess.Site.Port
	if port <= 0 {
		port = 22
	}
	caps := S2SEndpointCaps{
		SiteID:            sess.Site.ID,
		Host:              sess.Site.Host,
		Port:              port,
		ExecSupported:     sess.ExecSupported,
		RsyncAvailable:    sess.RsyncAvailable,
		RemoteHashCmd:     sess.RemoteHashCmd,
		AllowEphemeralKey: sess.Site.AllowS2SEphemeralKey,
		HasHostPublicKey:  sess.HostPublicKey != nil,
	}
	if sess.ExecSupported && sess.Site.AllowS2SEphemeralKey {
		pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		ok, reason := auth.ProbeAuthorizedKeysWritableAt(pctx, sess.Client, authKeysPath)
		caps.AuthKeysWritable = ok
		caps.AuthKeysProbeReason = reason
	}
	return caps
}

// probeRemoteTCP checks whether `fromClient` can reach `targetHost:targetPort` within 3 seconds.
func probeRemoteTCP(ctx context.Context, fromClient *ssh.Client, targetHost string, targetPort int) bool {
	return probeS2STCP(ctx, fromClient, []string{targetHost}, targetPort)[targetHost]
}
