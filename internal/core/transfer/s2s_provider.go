package transfer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
)

var errS2SAuthorizationRevoked = errors.New("S2S authorization revoked")

const passwordS2SHintTTL = 5 * time.Minute

type passwordS2SHint struct {
	initiator *ssh.Client
	peer      *ssh.Client
	keyPolicy [2]bool
	dialHost  string
	expiresAt time.Time
}

type PoolS2SProvider struct {
	pool           *sshpool.Pool
	prober         *S2SProber
	db             *store.DB
	loadPassword   func(string) (string, error)
	mu             sync.Mutex
	active         map[*authorizedS2STransport]string // transport -> site that received the temporary key
	passwordActive map[*authorizedS2STransport][2]string
	passwordHints  map[[2]string]passwordS2SHint
}

func NewPoolS2SProvider(pool *sshpool.Pool, db *store.DB, loadPassword func(string) (string, error)) *PoolS2SProvider {
	return &PoolS2SProvider{
		pool: pool, prober: NewS2SProber(), db: db, loadPassword: loadPassword,
		active:         make(map[*authorizedS2STransport]string),
		passwordActive: make(map[*authorizedS2STransport][2]string),
		passwordHints:  make(map[[2]string]passwordS2SHint),
	}
}

// Keep the connected identity and refresh authorization from the saved site.
func (p *PoolS2SProvider) authorizedSession(endpoint string) (*sshpool.ManagedSession, bool) {
	session, ok := p.pool.Get(strings.TrimPrefix(endpoint, "sftp:"))
	if !ok {
		return nil, false
	}
	current, err := p.db.GetSite(session.Site.ID)
	snapshot := *session
	sameIdentity := err == nil && current.Host == session.Site.Host &&
		current.Port == session.Site.Port && current.Username == session.Site.Username
	snapshot.Site.AllowS2SEphemeralKey = sameIdentity && current.AllowS2SEphemeralKey
	snapshot.Site.S2SPasswordInitiatorID = ""
	snapshot.Site.S2SPasswordInitiatorIDs = nil
	if sameIdentity && current.AuthType == session.Site.AuthType {
		snapshot.Site.S2SPasswordInitiatorID = current.S2SPasswordInitiatorID
		snapshot.Site.S2SPasswordInitiatorIDs = append([]string(nil), current.S2SPasswordInitiatorIDs...)
	}
	if !sameIdentity {
		return nil, false
	}
	return &snapshot, true
}

func (p *PoolS2SProvider) Probe(ctx context.Context, kind store.TaskKind, srcEndpoint, dstEndpoint string) S2SRouteDecision {
	src, ok1 := p.authorizedSession(srcEndpoint)
	dst, ok2 := p.authorizedSession(dstEndpoint)
	if !ok1 || !ok2 {
		return S2SRouteDecision{RouteMode: store.RouteRelay, Reason: "remote session unavailable"}
	}
	if p.loadPassword != nil {
		if mode, _ := p.preferredPasswordRoute(ctx, kind, src, dst, srcEndpoint, dstEndpoint); mode != store.RouteRelay {
			// Negotiate the actual transport in the worker, after enqueue. An
			// authorized password route already provides a direct candidate.
			return S2SRouteDecision{RouteMode: mode, Reason: "authorized S2S candidate"}
		}
	}
	return p.prober.Probe(ctx, kind, src, dst)
}

func (p *PoolS2SProvider) Open(ctx context.Context, kind store.TaskKind, taskID string, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error) {
	src, ok1 := p.authorizedSession(srcEndpoint)
	dst, ok2 := p.authorizedSession(dstEndpoint)
	if !ok1 || !ok2 {
		return nil, errors.New("remote session unavailable for S2S open")
	}
	if kind != store.TaskCopy && (src.RemoteHashCmd == "" || dst.RemoteHashCmd == "") {
		return nil, errors.New("remote full SHA-256 unavailable for S2S move")
	}
	pwdMode, recent := p.preferredPasswordRoute(ctx, kind, src, dst, srcEndpoint, dstEndpoint)
	if p.loadPassword == nil || pwdMode == store.RouteRelay {
		return p.openKey(ctx, taskID, mode, srcEndpoint, dstEndpoint)
	}
	if recent {
		return p.openPassword(ctx, kind, pwdMode, srcEndpoint, dstEndpoint)
	}

	// An opted-in pair can use password SSH as a last direct route after the
	// eligible temporary-key routes. Connection attempts stay local to this task.
	plan := &s2sRoutePlan{}
	if keyMode := p.prober.Probe(ctx, kind, src, dst).RouteMode; keyMode != store.RouteRelay {
		plan.remaining = append(plan.remaining, func(ctx context.Context) (S2STransport, error) {
			return p.openKey(ctx, taskID, keyMode, srcEndpoint, dstEndpoint)
		})
		if keyMode == store.RouteS2SPush && src.Site.AllowS2SEphemeralKey {
			pullOnly := *dst
			pullOnly.Site.AllowS2SEphemeralKey = false
			plan.remaining = append(plan.remaining, func(ctx context.Context) (S2STransport, error) {
				if p.prober.Probe(ctx, kind, src, &pullOnly).RouteMode != store.RouteS2SPull {
					return nil, errors.New("temporary-key pull unavailable")
				}
				return p.openKey(ctx, taskID, store.RouteS2SPull, srcEndpoint, dstEndpoint)
			})
		}
	}
	plan.remaining = append(plan.remaining, func(ctx context.Context) (S2STransport, error) {
		return p.openPassword(ctx, kind, pwdMode, srcEndpoint, dstEndpoint)
	})
	if err := plan.openNext(ctx); err != nil {
		return nil, err
	}
	return plan, nil
}

func (p *PoolS2SProvider) openKey(ctx context.Context, taskID string, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error) {
	// Serialize the authorization check and registration against revocation.
	p.mu.Lock()
	src, ok1 := p.authorizedSession(srcEndpoint)
	dst, ok2 := p.authorizedSession(dstEndpoint)
	if !ok1 || !ok2 {
		p.mu.Unlock()
		return nil, errors.New("remote session unavailable for S2S open")
	}
	passive := dst
	if mode == store.RouteS2SPull {
		passive = src
	}
	if !passive.Site.AllowS2SEphemeralKey {
		p.mu.Unlock()
		return nil, errS2SAuthorizationRevoked
	}
	scope, cancel := context.WithCancelCause(ctx)
	transport := &authorizedS2STransport{ctx: scope, cancel: cancel, provider: p}
	p.active[transport] = passive.Site.ID
	p.mu.Unlock()

	live, err := OpenLiveS2SSession(scope, taskID, mode, p.pool, src, dst)
	if err != nil {
		_ = transport.Close()
		return nil, err
	}
	return transport.activate(live)
}

func passwordRoute(kind store.TaskKind, src, dst *sshpool.ManagedSession) store.RouteMode {
	for _, session := range []*sshpool.ManagedSession{src, dst} {
		if !session.ExecSupported || !session.RsyncAvailable || session.HostPublicKey == nil ||
			(kind != store.TaskCopy && session.RemoteHashCmd == "") {
			return store.RouteRelay
		}
	}
	if permitsPasswordS2S(src.Site, dst.Site) {
		return store.RouteS2SPush
	}
	if permitsPasswordS2S(dst.Site, src.Site) {
		return store.RouteS2SPull
	}
	return store.RouteRelay
}

func (p *PoolS2SProvider) preferredPasswordRoute(ctx context.Context, kind store.TaskKind, src, dst *sshpool.ManagedSession, srcEndpoint, dstEndpoint string) (store.RouteMode, bool) {
	mode := passwordRoute(kind, src, dst)
	if mode != store.RouteRelay {
		if recent := p.recentPasswordRoute(src, dst); recent != store.RouteRelay {
			return recent, true
		}
	}
	if mode == store.RouteS2SPush && permitsPasswordS2S(dst.Site, src.Site) {
		// With mutual consent, keep the successful SSH direction when the
		// user reverses the copy. The task still opens only one password master.
		if last, err := p.db.LastDirectTransferInitiator(ctx, srcEndpoint, dstEndpoint); err == nil && last == dstEndpoint {
			return store.RouteS2SPull, false
		}
	}
	return mode, false
}

func (p *PoolS2SProvider) recentPasswordRoute(src, dst *sshpool.ManagedSession) store.RouteMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	push := p.passwordHintLocked(src, dst)
	pull := p.passwordHintLocked(dst, src)
	if pull.expiresAt.After(push.expiresAt) {
		return store.RouteS2SPull
	}
	if push.dialHost != "" {
		return store.RouteS2SPush
	}
	return store.RouteRelay
}

func (p *PoolS2SProvider) passwordHintLocked(initiator, peer *sshpool.ManagedSession) passwordS2SHint {
	pair := [2]string{initiator.Site.ID, peer.Site.ID}
	hint, ok := p.passwordHints[pair]
	if !ok {
		return passwordS2SHint{}
	}
	if hint.initiator != initiator.Client || hint.peer != peer.Client ||
		hint.keyPolicy != [2]bool{initiator.Site.AllowS2SEphemeralKey, peer.Site.AllowS2SEphemeralKey} ||
		!time.Now().Before(hint.expiresAt) || !permitsPasswordS2S(initiator.Site, peer.Site) {
		delete(p.passwordHints, pair)
		return passwordS2SHint{}
	}
	return hint
}

func permitsPasswordS2S(initiator, peer store.Site) bool {
	if initiator.ID == "" || initiator.ID == peer.ID || peer.AuthType != store.AuthPassword ||
		!containsString(peer.PasswordS2SInitiators(), initiator.ID) {
		return false
	}
	return true
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (p *PoolS2SProvider) openPassword(ctx context.Context, kind store.TaskKind, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error) {
	p.mu.Lock()
	src, ok1 := p.authorizedSession(srcEndpoint)
	dst, ok2 := p.authorizedSession(dstEndpoint)
	if !ok1 || !ok2 {
		p.mu.Unlock()
		return nil, errS2SAuthorizationRevoked
	}
	initiator, peer := src, dst
	if mode == store.RouteS2SPull {
		initiator, peer = dst, src
	}
	if (mode != store.RouteS2SPush && mode != store.RouteS2SPull) || passwordRoute(kind, initiator, peer) != store.RouteS2SPush {
		p.mu.Unlock()
		return nil, errS2SAuthorizationRevoked
	}
	scope, cancel := context.WithCancelCause(ctx)
	transport := &authorizedS2STransport{ctx: scope, cancel: cancel, provider: p}
	pair := [2]string{initiator.Site.ID, peer.Site.ID}
	p.passwordActive[transport] = pair
	hint := p.passwordHintLocked(initiator, peer)
	p.mu.Unlock()

	password, err := p.loadPassword(peer.Site.ID)
	if err != nil || password == "" {
		_ = transport.Close()
		return nil, errors.New("saved password unavailable for S2S")
	}
	if err := context.Cause(scope); err != nil {
		_ = transport.Close()
		return nil, err
	}
	live, err := openPasswordS2SWithPool(scope, mode, p.pool, initiator, peer, password, hint.dialHost)
	if err != nil {
		p.mu.Lock()
		if p.passwordHints[pair] == hint {
			delete(p.passwordHints, pair)
		}
		p.mu.Unlock()
		if cause := context.Cause(scope); cause != nil {
			err = cause
		}
		_ = transport.Close()
		return nil, err
	}
	transport.onFileTransferred = func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, ok := p.passwordActive[transport]; ok && context.Cause(scope) == nil {
			p.passwordHints[pair] = passwordS2SHint{
				initiator: initiator.Client, peer: peer.Client,
				keyPolicy: [2]bool{initiator.Site.AllowS2SEphemeralKey, peer.Site.AllowS2SEphemeralKey},
				dialHost:  live.dialHost,
				expiresAt: time.Now().Add(passwordS2SHintTTL),
			}
		}
	}
	return transport.activate(live)
}

func (p *PoolS2SProvider) RevokePasswordSite(siteID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pair := range p.passwordHints {
		if pair[0] == siteID || pair[1] == siteID {
			delete(p.passwordHints, pair)
		}
	}
	for transport, sites := range p.passwordActive {
		if siteID == sites[0] || siteID == sites[1] {
			transport.cancel(errS2SAuthorizationRevoked)
		}
	}
}

type s2sRoutePlan struct {
	S2STransport
	remaining []func(context.Context) (S2STransport, error)
}

func (s *s2sRoutePlan) openNext(ctx context.Context) error {
	var err error
	for len(s.remaining) > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		open := s.remaining[0]
		s.remaining = s.remaining[1:]
		s.S2STransport, err = open(ctx)
		if err == nil {
			return nil
		}
		var hostKeyErr *sshpool.HostKeyError
		if errors.As(err, &hostKeyErr) {
			break
		}
	}
	return err
}

func (s *s2sRoutePlan) TransferFile(ctx context.Context, item store.TransferItem, stage, partial string, progress func(RsyncProgress)) error {
	for {
		err := s.S2STransport.TransferFile(ctx, item, stage, partial, progress)
		if !errors.Is(err, errS2SKeyAuthentication) || len(s.remaining) == 0 {
			// Once a route has transferred a file, a later failure goes to relay.
			s.remaining = nil
			return err
		}
		_ = s.S2STransport.Close()
		if err := s.openNext(ctx); err != nil {
			return err
		}
	}
}

func (s *s2sRoutePlan) Close() error {
	if s.S2STransport != nil {
		return s.S2STransport.Close()
	}
	return nil
}

func (s *authorizedS2STransport) activate(live S2STransport) (S2STransport, error) {
	s.S2STransport = live
	if err := context.Cause(s.ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	context.AfterFunc(s.ctx, func() { _ = s.Close() })
	return s, nil
}

func (p *PoolS2SProvider) RevokeSite(siteID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for transport, passiveID := range p.active {
		if passiveID == siteID {
			transport.cancel(errS2SAuthorizationRevoked)
		}
	}
}

type authorizedS2STransport struct {
	S2STransport
	ctx               context.Context
	cancel            context.CancelCauseFunc
	provider          *PoolS2SProvider
	onFileTransferred func()
}

func (s *authorizedS2STransport) TransferFile(ctx context.Context, item store.TransferItem, stage, partial string, progress func(RsyncProgress)) error {
	if cause := context.Cause(s.ctx); cause != nil {
		return cause
	}
	transferCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	err := s.S2STransport.TransferFile(transferCtx, item, stage, partial, progress)
	if errors.Is(context.Cause(s.ctx), errS2SAuthorizationRevoked) {
		return errS2SAuthorizationRevoked
	}
	if err == nil && s.onFileTransferred != nil {
		s.onFileTransferred()
	}
	return err
}

func (s *authorizedS2STransport) Close() error {
	s.cancel(context.Canceled)
	s.provider.mu.Lock()
	delete(s.provider.active, s)
	delete(s.provider.passwordActive, s)
	s.provider.mu.Unlock()
	if s.S2STransport != nil {
		return s.S2STransport.Close()
	}
	return nil
}
