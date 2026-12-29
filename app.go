package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"suox/internal/core/agent"
	"suox/internal/core/auth"
	"suox/internal/core/edit"
	"suox/internal/core/ipc"
	sshpool "suox/internal/core/ssh"
	"suox/internal/core/store"
	syncdiff "suox/internal/core/sync"
	"suox/internal/core/transfer"
	"suox/internal/core/update"
	"suox/internal/core/vfs"
	"suox/internal/core/workspace"
)

const (
	ipcQueryTimeout   = 500 * time.Millisecond
	ipcControlTimeout = 25 * time.Second
)

type App struct {
	ctx          context.Context
	appDir       string
	db           *store.DB
	creds        *auth.CredentialStore
	pool         *sshpool.Pool
	localFS      *vfs.LocalFS
	queue        *transfer.Queue
	ipc          *ipc.Hub
	wsBridge     *workspace.Bridge
	agentSvc     *agent.Service
	s2sProvider  *transfer.PoolS2SProvider
	editMgr      *edit.Manager
	updater      *update.Service
	initErr      error
	eventSink    func(eventName string, data any)
	shuttingDown atomic.Bool
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
}

func NewApp() *App {
	return &App{
		localFS:    vfs.NewLocalFS(),
		updater:    update.New(appVersion),
		shutdownCh: make(chan struct{}),
	}
}

func (a *App) emitEvent(eventName string, data ...any) {
	if a.shuttingDown.Load() {
		return
	}
	if a.eventSink != nil {
		var payload any
		if len(data) > 0 {
			payload = data[0]
		}
		a.eventSink(eventName, payload)
		return
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, eventName, data...)
	}
}

// resolveAndMigrateAppStorage returns the SuoX config directory and SQLite path,
// seamlessly migrating any legacy ~/.config/tuu-sftp storage (database, WAL/SHM,
// and encrypted vault) into ~/.config/suox on first launch after upgrading.
func resolveAndMigrateAppStorage(cfgDir string) (appDir, dbPath string) {
	newDir := filepath.Join(cfgDir, "suox")
	newDB := filepath.Join(newDir, "suox.db")
	legacyDir := filepath.Join(cfgDir, "tuu-sftp")

	if _, err := os.Stat(newDB); err == nil {
		return newDir, newDB
	}
	if _, err := os.Stat(legacyDir); err == nil {
		if _, newDirErr := os.Stat(newDir); errors.Is(newDirErr, os.ErrNotExist) {
			if err := os.Rename(legacyDir, newDir); err == nil {
				renameLegacyDBFiles(newDir)
				return newDir, newDB
			}
		} else {
			// New directory already exists without suox.db; migrate individual files safely.
			migrateLegacyFilesIntoDir(legacyDir, newDir)
			if _, err := os.Stat(newDB); err == nil {
				return newDir, newDB
			}
		}
		// If rename failed (e.g., read-only parent or cross-device mount), fall back to legacy path
		// rather than starting with an empty profile.
		legacyDB := filepath.Join(legacyDir, "tuu-sftp.db")
		if _, err := os.Stat(legacyDB); err == nil {
			return legacyDir, legacyDB
		}
	}
	// Handle partial prior migration where suox/ contains tuu-sftp.db.
	renameLegacyDBFiles(newDir)
	return newDir, newDB
}

func renameLegacyDBFiles(dir string) {
	oldBase := filepath.Join(dir, "tuu-sftp.db")
	newBase := filepath.Join(dir, "suox.db")
	if _, err := os.Stat(oldBase); err != nil {
		return
	}
	if _, err := os.Stat(newBase); err == nil {
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		oldPath := oldBase + suffix
		newPath := newBase + suffix
		if _, err := os.Stat(oldPath); err == nil {
			_ = os.Rename(oldPath, newPath)
		}
	}
}

func migrateLegacyFilesIntoDir(legacyDir, newDir string) {
	entries, err := os.ReadDir(legacyDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		src := filepath.Join(legacyDir, e.Name())
		dstName := e.Name()
		if strings.HasPrefix(dstName, "tuu-sftp.db") {
			dstName = "suox.db" + strings.TrimPrefix(dstName, "tuu-sftp.db")
		}
		dst := filepath.Join(newDir, dstName)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		_ = os.Rename(src, dst)
	}
	_ = os.Remove(legacyDir)
}

func resolveConfigRootDir() string {
	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		home, _ := os.UserHomeDir()
		cfgDir = filepath.Join(home, ".config")
	}
	return cfgDir
}

func resolveDefaultAppStorage() (appDir, dbPath string) {
	if override := strings.TrimSpace(os.Getenv("SUOX_CONFIG_DIR")); override != "" {
		return override, filepath.Join(override, "suox.db")
	}
	return resolveAndMigrateAppStorage(resolveConfigRootDir())
}

// resolveAppDirReadOnly resolves the SuoX profile directory without performing
// any directory migration or write side effects (used by `suox mcp`).
func resolveAppDirReadOnly() string {
	if override := strings.TrimSpace(os.Getenv("SUOX_CONFIG_DIR")); override != "" {
		return override
	}
	cfgDir := resolveConfigRootDir()
	newDir := filepath.Join(cfgDir, "suox")
	if _, err := os.Stat(newDir); err == nil {
		return newDir
	}
	legacyDir := filepath.Join(cfgDir, "tuu-sftp")
	if _, err := os.Stat(legacyDir); err == nil {
		return legacyDir
	}
	return newDir
}

func (a *App) startup(ctx context.Context) {
	appDir, dbPath := resolveDefaultAppStorage()
	a.startupWithStorage(ctx, appDir, dbPath)
}

func (a *App) startupWithStorage(ctx context.Context, appDir, dbPath string) {
	a.ctx = ctx
	a.appDir = appDir
	_ = os.MkdirAll(appDir, 0o700)

	db, err := store.Open(dbPath)
	if err != nil {
		a.initErr = err
		return
	}
	a.db = db
	a.creds = auth.NewCredentialStore(appDir)
	kh := sshpool.NewKnownHostsManager("")
	a.pool = sshpool.NewPool(a.creds, kh)
	a.queue = transfer.NewQueue(a.db, a.resolveEndpoint, func(ev transfer.ProgressEvent) {
		a.emitEvent("transfer:progress", ev)
		if a.ipc != nil {
			a.ipc.BroadcastProgress(ev)
		}
	})
	a.s2sProvider = transfer.NewPoolS2SProvider(a.pool, a.db, a.creds.Get)
	a.queue.SetS2SProvider(a.s2sProvider)
	a.wsBridge = workspace.NewBridge("", func(eventName string, payload any) {
		a.emitEvent(eventName, payload)
	})
	a.agentSvc = agent.NewService(&appAgentHost{app: a})

	if hub, err := ipc.Start(appDir, ipc.Handlers{
		RunningTasks: a.queue.RunningSnapshots,
		PauseTask: func(taskID string) (bool, error) {
			if !a.queue.IsRunning(taskID) {
				return false, nil
			}
			return true, a.queue.PauseTask(taskID)
		},
		CancelTask: func(taskID string) (bool, error) {
			if !a.queue.IsRunning(taskID) {
				return false, nil
			}
			return true, a.queue.CancelTask(taskID)
		},
		OnProgress: func(ev transfer.ProgressEvent) {
			a.emitEvent("transfer:progress", ev)
		},
		OnTasksChanged: func() {
			a.emitEvent("transfer:sync")
		},
		OnPeerLost: a.handlePeerLost,
		HandleCustomRPC: func(ctx context.Context, method string, payload json.RawMessage, peer ipc.PeerIdentity) (any, string, error) {
			return a.handleCustomIPCRPC(ctx, method, payload, peer)
		},
	}); err == nil {
		a.ipc = hub
		a.wsBridge.SetWindowID(hub.ID())
		a.queue.SetExternalRunningProvider(func() map[string]transfer.ProgressEvent {
			qctx, cancel := context.WithTimeout(context.Background(), ipcQueryTimeout)
			defer cancel()
			return hub.ExternalRunningTasks(qctx)
		})
	}

	_ = a.queue.ReconcileStaleTasksOnStartup()
	a.editMgr = edit.NewManager("", a.resolveEndpoint, func(ev edit.EditEvent) {
		a.emitEvent("edit:event", ev)
	})
	go func() {
		a.editMgr.PruneStaleCache(edit.DefaultCacheMaxAge, edit.DefaultCacheMaxBytes)
	}()
	a.pool.SetOnDisconnect(a.handleSiteDisconnected)
	a.pool.SetOnReconnect(a.handleSiteReconnected)
}

func (a *App) handlePeerLost() {
	if a.shuttingDown.Load() || a.queue == nil {
		return
	}
	go func() {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-a.shutdownCh:
			return
		}
		if a.shuttingDown.Load() || a.queue == nil || a.db == nil {
			return
		}
		_ = a.queue.ReconcileStaleTasksOnStartup()
		a.emitEvent("transfer:sync")
	}()
}

func (a *App) handleSiteDisconnected(siteID string) {
	if a.queue != nil {
		a.queue.SuspendTasksForEndpoint("sftp:" + siteID)
	}
	if a.s2sProvider != nil {
		a.s2sProvider.RevokePasswordSite(siteID)
	}
	a.emitEvent("site:disconnected", disconnectEvent{SiteID: siteID})
}

func (a *App) handleSiteReconnected(siteID string) {
	resumed := 0
	if a.queue != nil {
		resumed = a.queue.ResumeTasksForEndpoint("sftp:" + siteID)
	}
	if resumed > 0 && a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	a.recoverInterruptedEdits("sftp:" + siteID)
	a.emitEvent("site:reconnected", reconnectEvent{SiteID: siteID, Resumed: resumed})
}

func (a *App) domReady(ctx context.Context) {
	a.ctx = ctx
	clearWindowMaxSizeConstraint(windowMinWidth, windowMinHeight)
	configureWebKitRendering()
}

func (a *App) shutdown(ctx context.Context) {
	a.shuttingDown.Store(true)
	a.shutdownOnce.Do(func() {
		if a.shutdownCh != nil {
			close(a.shutdownCh)
		}
	})
	if a.editMgr != nil {
		a.editMgr.CloseAll()
	}
	if a.agentSvc != nil {
		a.agentSvc.Approvals().KillAll(1 << 62)
	}
	var doneChans []chan struct{}
	if a.queue != nil {
		doneChans = a.queue.CancelAllForShutdown()
		transfer.WaitDoneChannels(doneChans, 1*time.Second)
	}
	if a.pool != nil {
		a.pool.CloseAll()
	}
	if len(doneChans) > 0 {
		transfer.WaitDoneChannels(doneChans, 1500*time.Millisecond)
	}
	if a.ipc != nil {
		if len(doneChans) > 0 {
			a.ipc.BroadcastTasksChangedSync(300 * time.Millisecond)
		}
		_ = a.ipc.Close()
	}
	if a.db != nil {
		_ = a.db.Close()
	}
}

func (a *App) endpointInfoForSession(siteID string, sess *sshpool.ManagedSession) (transfer.EndpointInfo, error) {
	policy, err := a.db.GetSite(siteID)
	if err != nil {
		return transfer.EndpointInfo{}, fmt.Errorf("load transfer policy for site %s: %w", siteID, err)
	}
	site := sess.Site
	site.ConservativeMove = policy.ConservativeMove
	return transfer.EndpointInfo{FS: sess.FS, Site: site}, nil
}

func (a *App) resolveEndpoint(endpointID string) (transfer.EndpointInfo, error) {
	if endpointID == "" || endpointID == "local" {
		return transfer.EndpointInfo{FS: a.localFS}, nil
	}
	if a.pool == nil || a.db == nil {
		return transfer.EndpointInfo{}, errors.New("application not initialized")
	}
	siteID := strings.TrimPrefix(endpointID, "sftp:")
	sess, ok := a.pool.Get(siteID)
	if !ok {
		return transfer.EndpointInfo{}, fmt.Errorf("site %s is not connected", siteID)
	}
	return a.endpointInfoForSession(siteID, sess)
}

// resolveEndpointAutoReconnect resolves endpointID, automatically reconnecting a
// disconnected remote site on demand (Xftp-style recovery on refresh/action).
func (a *App) resolveEndpointAutoReconnect(ctx context.Context, endpointID string) (transfer.EndpointInfo, *sshpool.ManagedSession, error) {
	if endpointID == "" || endpointID == "local" {
		return transfer.EndpointInfo{FS: a.localFS}, nil, nil
	}
	if a.pool == nil || a.db == nil {
		return transfer.EndpointInfo{}, nil, errors.New("application not initialized")
	}
	siteID := strings.TrimPrefix(endpointID, "sftp:")
	if sess, ok := a.pool.Get(siteID); ok {
		ep, err := a.endpointInfoForSession(siteID, sess)
		return ep, sess, err
	}
	site, err := a.db.GetSite(siteID)
	if err != nil {
		return transfer.EndpointInfo{}, nil, fmt.Errorf("site %s is not connected", siteID)
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	sess, reconnected, err := a.pool.Reconnect(rctx, site, nil)
	if err != nil {
		return transfer.EndpointInfo{}, nil, err
	}
	if reconnected {
		a.handleSiteReconnected(siteID)
	}
	ep, err := a.endpointInfoForSession(siteID, sess)
	return ep, sess, err
}

// withReadReconnect runs an idempotent read operation and, if the underlying SSH/SFTP
// transport died silently (e.g. after sleep or network switch), drops the stale session,
// reconnects once, and retries transparently.
func withReadReconnect[T any](a *App, ctx context.Context, endpointID string, op func(transfer.EndpointInfo) (T, error)) (T, error) {
	var zero T
	ep, sess, err := a.resolveEndpointAutoReconnect(ctx, endpointID)
	if err != nil {
		return zero, err
	}
	res, err := op(ep)
	if err == nil || sess == nil || !sshpool.IsConnectionLostError(err) {
		return res, err
	}

	siteID := strings.TrimPrefix(endpointID, "sftp:")
	site, siteErr := a.db.GetSite(siteID)
	if siteErr != nil {
		return zero, err
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	newSess, reconnected, reconnErr := a.pool.Reconnect(rctx, site, sess)
	if reconnErr != nil {
		return zero, reconnErr
	}
	if reconnected {
		a.handleSiteReconnected(siteID)
	}
	newEp, epErr := a.endpointInfoForSession(siteID, newSess)
	if epErr != nil {
		return zero, epErr
	}
	return op(newEp)
}

type disconnectEvent struct {
	SiteID string `json:"siteID"`
}

type reconnectEvent struct {
	SiteID  string `json:"siteID"`
	Resumed int    `json:"resumed"`
}

type BootstrapInfo struct {
	AppVersion    string               `json:"appVersion"`
	HomeDir       string               `json:"homeDir"`
	VaultMode     auth.BackendMode     `json:"vaultMode"`
	VaultUnlocked bool                 `json:"vaultUnlocked"`
	HasVaultFile  bool                 `json:"hasVaultFile"`
	Sites         []store.Site         `json:"sites"`
	Tasks         []store.TransferTask `json:"tasks"`
	InitError     string               `json:"initError,omitempty"`
}

func (a *App) GetBootstrapInfo() BootstrapInfo {
	home, _ := os.UserHomeDir()
	if home == "" {
		home = "/"
	}
	info := BootstrapInfo{
		AppVersion: appVersion,
		HomeDir:    home,
		Sites:      []store.Site{},
		Tasks:      []store.TransferTask{},
	}
	if a.initErr != nil {
		info.InitError = a.initErr.Error()
		return info
	}
	if a.creds != nil {
		info.VaultMode = a.creds.Mode()
		info.VaultUnlocked = a.creds.IsUnlocked()
		info.HasVaultFile = a.creds.HasVaultFile()
	}
	if a.db != nil {
		if sites, err := a.db.ListSites(); err == nil {
			info.Sites = sites
		}
		if tasks, err := a.db.ListTasks(); err == nil {
			a.decorateRunningTasks(tasks)
			info.Tasks = tasks
		}
	}
	return info
}

func (a *App) UnlockVault(masterPassword string) error {
	if a.creds == nil {
		return errors.New("credential store unavailable")
	}
	return a.creds.UnlockVault(masterPassword)
}

func (a *App) ListSites() ([]store.Site, error) {
	if a.db == nil {
		return nil, errors.New("database not initialized")
	}
	return a.db.ListSites()
}

func (a *App) SaveSite(site store.Site, secret string) (store.Site, error) {
	if a.db == nil {
		return store.Site{}, errors.New("database not initialized")
	}
	previous, _ := a.db.GetSite(site.ID)
	saved, err := a.db.UpsertSite(site)
	if err != nil {
		return store.Site{}, err
	}
	if a.s2sProvider != nil && !saved.AllowS2SEphemeralKey {
		a.s2sProvider.RevokeSite(saved.ID)
	}
	if a.s2sProvider != nil && (!slices.Equal(previous.PasswordS2SInitiators(), saved.PasswordS2SInitiators()) ||
		previous.Host != saved.Host || previous.Port != saved.Port || previous.Username != saved.Username ||
		previous.AuthType != saved.AuthType || secret != "") {
		a.s2sProvider.RevokePasswordSite(saved.ID)
	}
	if secret != "" && a.creds != nil {
		if err := a.creds.Set(saved.ID, secret); err != nil {
			return saved, fmt.Errorf("site saved, but failed to save secret: %w", err)
		}
	}
	return saved, nil
}

func (a *App) DeleteSite(siteID string) error {
	if a.db == nil {
		return errors.New("database not initialized")
	}
	// Remove the credential first so a failure leaves the site intact and retryable.
	if a.creds != nil && a.creds.IsUnlocked() {
		if err := a.creds.Delete(siteID); err != nil {
			return fmt.Errorf("delete stored credential: %w", err)
		}
	}
	if err := a.db.DeleteSite(siteID); err != nil {
		return err
	}
	if a.s2sProvider != nil {
		a.s2sProvider.RevokePasswordSite(siteID)
	}
	if a.pool != nil {
		a.pool.Disconnect(siteID)
	}
	return nil
}

func (a *App) ImportSSHConfig() ([]store.Site, error) {
	if a.db == nil {
		return nil, errors.New("database not initialized")
	}
	parsed, err := sshpool.ParseSSHConfig("")
	if err != nil {
		return nil, err
	}
	existing, _ := a.db.ListSites()
	seen := make(map[string]bool, len(existing))
	for _, s := range existing {
		seen[fmt.Sprintf("%s@%s:%d", s.Username, s.Host, s.Port)] = true
	}
	imported := make([]store.Site, 0)
	for _, s := range parsed {
		key := fmt.Sprintf("%s@%s:%d", s.Username, s.Host, s.Port)
		if seen[key] {
			continue
		}
		saved, err := a.db.UpsertSite(s)
		if err == nil {
			imported = append(imported, saved)
			seen[key] = true
		}
	}
	return imported, nil
}

type ConnectResult struct {
	Connected     bool                  `json:"connected"`
	EndpointID    string                `json:"endpointId,omitempty"`
	InitialDir    string                `json:"initialDir,omitempty"`
	ExecSupported bool                  `json:"execSupported"`
	RemoteHashCmd string                `json:"remoteHashCmd,omitempty"`
	HostKeyPrompt *sshpool.HostKeyError `json:"hostKeyPrompt,omitempty"`
	Error         string                `json:"error,omitempty"`
}

func (a *App) ConnectSite(siteID string, secretOverride string) ConnectResult {
	if a.db == nil || a.pool == nil {
		return ConnectResult{Error: "application not initialized"}
	}
	site, err := a.db.GetSite(siteID)
	if err != nil {
		return ConnectResult{Error: err.Error()}
	}
	cctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	sess, err := a.pool.Connect(cctx, site, secretOverride)
	if err != nil {
		var hkErr *sshpool.HostKeyError
		if errors.As(err, &hkErr) {
			return ConnectResult{HostKeyPrompt: hkErr}
		}
		return ConnectResult{Error: err.Error()}
	}
	initDir := site.DefaultRemoteDir
	if initDir == "" {
		if pwd, err := sess.FS.Getwd(cctx); err == nil && pwd != "" {
			initDir = pwd
		} else {
			initDir = "/"
		}
	}
	a.recoverInterruptedEdits(sess.FS.ID())
	return ConnectResult{
		Connected:     true,
		EndpointID:    sess.FS.ID(),
		InitialDir:    initDir,
		ExecSupported: sess.ExecSupported,
		RemoteHashCmd: sess.RemoteHashCmd,
	}
}

func (a *App) TrustHostKey(knownHostLine string) error {
	if a.pool == nil {
		return errors.New("pool not initialized")
	}
	return a.pool.KnownHosts().TrustHostLine(knownHostLine)
}

func (a *App) DisconnectSite(siteID string) {
	if a.pool != nil {
		a.pool.Disconnect(siteID)
	}
}

// ReconnectSite explicitly recovers a disconnected or dead remote site session,
// returning HostKeyPrompt when host key verification requires user confirmation.
func (a *App) ReconnectSite(siteID string) ConnectResult {
	if a.db == nil || a.pool == nil {
		return ConnectResult{Error: "application not initialized"}
	}
	site, err := a.db.GetSite(siteID)
	if err != nil {
		return ConnectResult{Error: err.Error()}
	}
	stale, _ := a.pool.Get(siteID)
	rctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()
	sess, reconnected, err := a.pool.Reconnect(rctx, site, stale)
	if err != nil {
		var hkErr *sshpool.HostKeyError
		if errors.As(err, &hkErr) {
			return ConnectResult{HostKeyPrompt: hkErr}
		}
		return ConnectResult{Error: err.Error()}
	}
	if reconnected {
		a.handleSiteReconnected(siteID)
	}
	return ConnectResult{
		Connected:     true,
		EndpointID:    sess.FS.ID(),
		ExecSupported: sess.ExecSupported,
		RemoteHashCmd: sess.RemoteHashCmd,
	}
}

func (a *App) ListDir(endpointID, dirPath string) ([]vfs.Entry, error) {
	return withReadReconnect(a, a.ctx, endpointID, func(ep transfer.EndpointInfo) ([]vfs.Entry, error) {
		lctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		defer cancel()
		return ep.FS.List(lctx, dirPath)
	})
}

// singleName rejects anything that is not exactly one path component, so the
// mkdir/rename entry points can never address a location outside the given directory.
func singleName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("invalid name %q: must be a single path component", name)
	}
	return nil
}

func (a *App) MakeDir(endpointID, parentDir, name string) error {
	if err := singleName(name); err != nil {
		return err
	}
	ep, _, err := a.resolveEndpointAutoReconnect(a.ctx, endpointID)
	if err != nil {
		return err
	}
	return ep.FS.MkdirAll(a.ctx, ep.FS.Join(parentDir, name))
}

func (a *App) CreateFile(endpointID, parentDir, name string) error {
	if err := singleName(name); err != nil {
		return err
	}
	ep, _, err := a.resolveEndpointAutoReconnect(a.ctx, endpointID)
	if err != nil {
		return err
	}
	target := ep.FS.Join(parentDir, name)
	if _, err := ep.FS.Stat(a.ctx, target); err == nil {
		return vfs.ErrAlreadyExists
	} else if !errors.Is(err, vfs.ErrNotFound) {
		return err
	}
	w, err := ep.FS.OpenWriteAt(a.ctx, target, 0o644)
	if err != nil {
		return err
	}
	return w.Close()
}

func (a *App) RenamePath(endpointID, oldPath, newName string) error {
	if err := singleName(newName); err != nil {
		return err
	}
	ep, _, err := a.resolveEndpointAutoReconnect(a.ctx, endpointID)
	if err != nil {
		return err
	}
	newPath := ep.FS.Join(ep.FS.Dir(oldPath), newName)
	return ep.FS.RenameNoReplace(a.ctx, oldPath, newPath)
}

func (a *App) RemovePath(endpointID, targetPath string, recursive bool) error {
	ep, _, err := a.resolveEndpointAutoReconnect(a.ctx, endpointID)
	if err != nil {
		return err
	}
	err = ep.FS.Remove(a.ctx, targetPath, recursive)
	if errors.Is(err, vfs.ErrNotFound) {
		return nil
	}
	return err
}

func (a *App) EnqueueTransfer(req transfer.EnqueueRequest) (store.TransferTask, error) {
	if a.queue == nil {
		return store.TransferTask{}, errors.New("transfer queue not initialized")
	}
	if strings.HasPrefix(req.SrcEndpoint, "sftp:") {
		if _, _, err := a.resolveEndpointAutoReconnect(a.ctx, req.SrcEndpoint); err != nil {
			return store.TransferTask{}, err
		}
	}
	if strings.HasPrefix(req.DstEndpoint, "sftp:") && req.DstEndpoint != req.SrcEndpoint {
		if _, _, err := a.resolveEndpointAutoReconnect(a.ctx, req.DstEndpoint); err != nil {
			return store.TransferTask{}, err
		}
	}
	task, err := a.queue.Enqueue(a.ctx, req)
	if err != nil {
		return store.TransferTask{}, err
	}
	if a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return task, nil
}

func (a *App) SetS2SMaxConcurrent(limit int) {
	if a.queue != nil {
		a.queue.SetS2SMaxConcurrent(limit)
	}
}

func (a *App) ChooseSnapshotDirectory(title string) (string, error) {
	if a.ctx == nil {
		return "", errors.New("application not initialized")
	}
	home, _ := os.UserHomeDir()
	return runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title: title, DefaultDirectory: home, CanCreateDirectories: true,
	})
}

func applySnapshotToTask(t *store.TransferTask, ev transfer.ProgressEvent) {
	if ev.State != "" && !ev.State.IsTerminal() && ev.State != store.StatePaused && ev.State != store.StateFailed {
		t.State = ev.State
	}
	if ev.RouteMode != "" {
		t.RouteMode = ev.RouteMode
	}
	if ev.TotalBytes > 0 {
		t.TotalBytes = ev.TotalBytes
	}
	if ev.TransferredBytes > t.TransferredBytes {
		t.TransferredBytes = ev.TransferredBytes
	}
}

func (a *App) externalRunningTasks() map[string]transfer.ProgressEvent {
	if a.ipc == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ipcQueryTimeout)
	defer cancel()
	return a.ipc.ExternalRunningTasks(ctx)
}

func (a *App) decorateRunningTasks(tasks []store.TransferTask) {
	var local map[string]transfer.ProgressEvent
	if a.queue != nil {
		local = a.queue.RunningSnapshots()
	}
	remote := a.externalRunningTasks()
	for i := range tasks {
		id := tasks[i].ID
		if ev, ok := local[id]; ok {
			tasks[i].Running = true
			applySnapshotToTask(&tasks[i], ev)
			continue
		}
		if ev, ok := remote[id]; ok {
			tasks[i].Running = true
			applySnapshotToTask(&tasks[i], ev)
		}
	}
}

func (a *App) ListTasks() ([]store.TransferTask, error) {
	if a.db == nil {
		return nil, errors.New("database not initialized")
	}
	tasks, err := a.db.ListTasks()
	if err != nil {
		return nil, err
	}
	a.decorateRunningTasks(tasks)
	return tasks, nil
}

func (a *App) ListTaskItems(taskID string) ([]store.TransferItem, error) {
	if a.db == nil {
		return nil, errors.New("database not initialized")
	}
	return a.db.ListItemsByTask(taskID)
}

func (a *App) PauseTask(taskID string) error {
	if a.queue == nil {
		return errors.New("transfer queue not initialized")
	}
	if !a.queue.IsRunning(taskID) && a.ipc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), ipcControlTimeout)
		handled, err := a.ipc.PauseRemoteTask(ctx, taskID)
		cancel()
		if handled {
			return err
		}
	}
	if err := a.queue.PauseTask(taskID); err != nil {
		return err
	}
	if a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return nil
}

func (a *App) ResumeTask(taskID string) error {
	if a.queue == nil || a.db == nil {
		return errors.New("transfer queue not initialized")
	}
	if a.queue.IsRunning(taskID) {
		return nil
	}
	if remote := a.externalRunningTasks(); remote != nil {
		if _, activeElsewhere := remote[taskID]; activeElsewhere {
			return nil
		}
	}
	task, err := a.db.GetTask(taskID)
	if err != nil {
		return err
	}
	if task.State.IsTerminal() {
		return fmt.Errorf("cannot resume task in terminal state %q", task.State)
	}
	if strings.HasPrefix(task.SrcEndpoint, "sftp:") {
		if _, _, err := a.resolveEndpointAutoReconnect(a.ctx, task.SrcEndpoint); err != nil {
			return err
		}
	}
	if strings.HasPrefix(task.DstEndpoint, "sftp:") && task.DstEndpoint != task.SrcEndpoint {
		if _, _, err := a.resolveEndpointAutoReconnect(a.ctx, task.DstEndpoint); err != nil {
			return err
		}
	}
	if err := a.queue.ResumeTask(taskID); err != nil {
		return err
	}
	if a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return nil
}

func (a *App) CancelTask(taskID string) error {
	if a.queue == nil {
		return errors.New("transfer queue not initialized")
	}
	if !a.queue.IsRunning(taskID) && a.ipc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), ipcControlTimeout)
		handled, err := a.ipc.CancelRemoteTask(ctx, taskID)
		cancel()
		if handled {
			return err
		}
	}
	if err := a.queue.CancelTask(taskID); err != nil {
		return err
	}
	if a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return nil
}

func (a *App) DeleteTask(taskID string) error {
	if a.db == nil {
		return errors.New("database not initialized")
	}
	if a.queue != nil && a.queue.IsRunning(taskID) {
		return errors.New("cannot delete a running task")
	}
	if remote := a.externalRunningTasks(); remote != nil {
		if _, activeElsewhere := remote[taskID]; activeElsewhere {
			return errors.New("cannot delete a task running in another window")
		}
	}
	if err := a.db.DeleteTask(taskID); err != nil {
		return err
	}
	if a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return nil
}

func (a *App) ClearFinishedTasks() error {
	if a.db == nil {
		return errors.New("database not initialized")
	}
	if err := a.db.ClearFinishedTasks(); err != nil {
		return err
	}
	if a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return nil
}

// recoverInterruptedEdits reconciles edit-upload residue in the background so
// connecting is never blocked by remote cleanup.
func (a *App) recoverInterruptedEdits(endpointID string) {
	if a.editMgr == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		a.editMgr.RecoverCrashedEdits(ctx, endpointID)
	}()
}

func (a *App) OpenRemoteEdit(endpointID, remotePath, editorCmd string) (edit.SessionInfo, error) {
	if a.editMgr == nil {
		return edit.SessionInfo{}, errors.New("edit manager not initialized")
	}
	if strings.HasPrefix(endpointID, "sftp:") {
		if _, _, err := a.resolveEndpointAutoReconnect(a.ctx, endpointID); err != nil {
			return edit.SessionInfo{}, err
		}
	}
	return a.editMgr.OpenRemoteFile(a.ctx, endpointID, remotePath, editorCmd)
}

func (a *App) ListEditSessions() []edit.SessionInfo {
	if a.editMgr == nil {
		return nil
	}
	return a.editMgr.ListSessions()
}

func (a *App) StopEditSession(sessionID string) {
	if a.editMgr != nil {
		a.editMgr.StopSession(sessionID)
	}
}

func (a *App) DetectEditors() []edit.EditorCandidate {
	return edit.DetectLocalEditors()
}

func (a *App) CompareDirectories(req syncdiff.CompareRequest) (syncdiff.CompareSummary, error) {
	return syncdiff.CompareDirs(a.ctx, a.resolveEndpoint, req)
}

func (a *App) ExecuteSyncPlan(
	leftEndpoint, leftDir, rightEndpoint, rightDir string,
	direction syncdiff.SyncDirection,
	entries []syncdiff.DiffEntry,
	preferSnapshotDownload bool,
	serverToServer transfer.ServerToServerPolicy,
) ([]store.TransferTask, error) {
	if a.queue == nil {
		return nil, errors.New("transfer queue not initialized")
	}
	reqs := syncdiff.BuildSyncPlan(leftEndpoint, leftDir, rightEndpoint, rightDir, direction, entries)
	tasks := make([]store.TransferTask, 0, len(reqs))
	for _, r := range reqs {
		r.PreferSnapshotDownload = preferSnapshotDownload
		r.ServerToServer = serverToServer
		t, err := a.queue.Enqueue(a.ctx, r)
		if err != nil {
			if len(tasks) > 0 && a.ipc != nil {
				a.ipc.BroadcastTasksChanged()
			}
			return tasks, err
		}
		tasks = append(tasks, t)
	}
	if len(tasks) > 0 && a.ipc != nil {
		a.ipc.BroadcastTasksChanged()
	}
	return tasks, nil
}

func (a *App) PredictTransferRoute(srcEndpoint, dstEndpoint string) transfer.S2SRouteDecision {
	if srcEndpoint == "" || srcEndpoint == "local" {
		if dstEndpoint == "" || dstEndpoint == "local" {
			return transfer.S2SRouteDecision{RouteMode: store.RouteLocal, Reason: "Local filesystem"}
		}
		return transfer.S2SRouteDecision{RouteMode: store.RouteSFTP, Reason: "Local <-> Remote pipelined SFTP"}
	}
	if dstEndpoint == "" || dstEndpoint == "local" {
		return transfer.S2SRouteDecision{RouteMode: store.RouteSFTP, Reason: "Remote <-> Local pipelined SFTP"}
	}
	if srcEndpoint == dstEndpoint {
		if ep, err := a.resolveEndpoint(srcEndpoint); err == nil {
			if fs, ok := ep.FS.(*vfs.SftpFS); ok && fs.SupportsRemoteCopy() {
				return transfer.S2SRouteDecision{RouteMode: store.RouteSameHostCopy, Reason: "Server-side copy"}
			}
		}
		return transfer.S2SRouteDecision{RouteMode: store.RouteSFTP, Reason: "Same-site SFTP copy"}
	}
	if a.s2sProvider != nil {
		return a.s2sProvider.Probe(a.ctx, store.TaskCopy, srcEndpoint, dstEndpoint)
	}
	return transfer.S2SRouteDecision{RouteMode: store.RouteRelay, Reason: "Local in-memory streaming relay"}
}
