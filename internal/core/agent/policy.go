package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

type OpClass string

const (
	OpRead        OpClass = "read"
	OpUI          OpClass = "ui"
	OpWrite       OpClass = "write"
	OpTransfer    OpClass = "transfer"
	OpDestructive OpClass = "destructive"
	OpControl     OpClass = "control"
)

// PolicyDecision describes the result of evaluating an Agent request against
// global settings, tier rules, per-site opt-in, and path allowlists.
type PolicyDecision struct {
	Allowed          bool
	RequiresApproval bool
	RiskLevel        string
	RuleResult       string // allow, require_approval, deny
}

// EvaluateOperation enforces global enablement, tier capabilities, and per-site opt-in.
func EvaluateOperation(
	settings store.AgentSettings,
	op OpClass,
	endpointID string,
	site *store.Site,
	isCrossSiteTransfer bool,
) (PolicyDecision, *Error) {
	if !settings.Enabled {
		return PolicyDecision{RuleResult: "deny"}, NewError(
			CodeAgentDisabled,
			"Agent integration is disabled in SuoX Preferences",
			false,
			nil,
		)
	}

	// Endpoint authorization check.
	if endpointID != "" {
		if endpointID == "local" {
			if !settings.AllowLocal {
				return PolicyDecision{RuleResult: "deny"}, NewError(
					CodeSiteDenied,
					"Local filesystem access is disabled for Agent in SuoX Preferences",
					false,
					map[string]any{"endpointId": "local"},
				)
			}
		} else if strings.HasPrefix(endpointID, "sftp:") {
			if site == nil || !site.AgentOptIn {
				return PolicyDecision{RuleResult: "deny"}, NewError(
					CodeSiteDenied,
					fmt.Sprintf("Site %q has not enabled Agent access in Site Manager", endpointID),
					false,
					map[string]any{"endpointId": endpointID},
				)
			}
		}
	}

	switch settings.Tier {
	case store.AgentTierReadOnly:
		if op == OpRead {
			return PolicyDecision{Allowed: true, RuleResult: "allow"}, nil
		}
		return PolicyDecision{RuleResult: "deny"}, NewError(
			CodeTierDenied,
			fmt.Sprintf("Agent permission tier %q does not allow %s operations", settings.Tier, op),
			false,
			map[string]any{"tier": settings.Tier, "operation": op},
		)

	case store.AgentTierReadTransfer:
		switch op {
		case OpRead, OpUI, OpTransfer:
			return PolicyDecision{Allowed: true, RuleResult: "allow"}, nil
		default:
			return PolicyDecision{RuleResult: "deny"}, NewError(
				CodeTierDenied,
				fmt.Sprintf("Agent permission tier %q forbids destructive operations (%s)", settings.Tier, op),
				false,
				map[string]any{"tier": settings.Tier, "operation": op},
			)
		}

	case store.AgentTierFullApproval:
		switch op {
		case OpRead, OpUI:
			return PolicyDecision{Allowed: true, RuleResult: "allow"}, nil
		case OpDestructive, OpWrite, OpControl:
			return PolicyDecision{
				Allowed:          true,
				RequiresApproval: true,
				RiskLevel:        "high",
				RuleResult:       "require_approval",
			}, nil
		case OpTransfer:
			if isCrossSiteTransfer {
				return PolicyDecision{
					Allowed:          true,
					RequiresApproval: true,
					RiskLevel:        "medium",
					RuleResult:       "require_approval",
				}, nil
			}
			return PolicyDecision{Allowed: true, RuleResult: "allow"}, nil
		default:
			return PolicyDecision{RuleResult: "deny"}, NewError(CodeTierDenied, "unsupported op", false, nil)
		}

	default:
		return PolicyDecision{RuleResult: "deny"}, NewError(CodeTierDenied, "unknown agent permission tier", false, nil)
	}
}

// isSensitivePath blocks access to SSH keys, GPG keyrings, and SuoX's own vault/DB.
func isSensitivePath(cleanSlash string) bool {
	lower := strings.ToLower(cleanSlash)
	blockedSegments := []string{
		"/.ssh",
		"/.gnupg",
		"/.config/suox/vault.enc",
		"/.config/suox/suox.db",
		"/.config/suox/suox.db-wal",
		"/.config/suox/suox.db-shm",
		"/.config/tuu-sftp/vault.enc",
		"/.config/tuu-sftp/tuu-sftp.db",
	}
	for _, seg := range blockedSegments {
		if lower == seg || strings.HasSuffix(lower, seg) || strings.Contains(lower, seg+"/") {
			return true
		}
	}
	if lower == "/etc/shadow" || lower == "/etc/gshadow" {
		return true
	}
	return false
}

func pathWithinPrefix(cleanTarget, cleanPrefix string) bool {
	if cleanPrefix == "/" {
		return strings.HasPrefix(cleanTarget, "/")
	}
	return cleanTarget == cleanPrefix || strings.HasPrefix(cleanTarget, cleanPrefix+"/")
}

func hasRawTraversal(raw string) bool {
	norm := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// ValidatePath checks path normalization, sensitive path denylist, symlink escape
// prevention, and per-endpoint path prefix allowlists.
func ValidatePath(
	ctx context.Context,
	fs vfs.FileSystem,
	endpointID string,
	rawPath string,
	requireWrite bool,
	rules []store.AgentPathRule,
) (string, *Error) {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, '\x00') {
		return "", NewError(CodeInvalidRequest, "path must be a non-empty valid path", false, nil)
	}
	if hasRawTraversal(rawPath) {
		return "", NewError(CodePathOutOfScope, "path traversal ('..') is not permitted for Agent operations", false, map[string]any{"path": rawPath})
	}

	var cleanPath string
	if fs.Kind() == vfs.EndpointLocal {
		if !filepath.IsAbs(rawPath) {
			return "", NewError(CodeInvalidRequest, "local path must be absolute", false, map[string]any{"path": rawPath})
		}
		cleanPath = filepath.Clean(rawPath)
	} else {
		p := strings.ReplaceAll(rawPath, "\\", "/")
		if !strings.HasPrefix(p, "/") {
			return "", NewError(CodeInvalidRequest, "remote path must be absolute", false, map[string]any{"path": rawPath})
		}
		cleanPath = path.Clean(p)
	}

	if isSensitivePath(filepath.ToSlash(cleanPath)) {
		return "", NewError(CodePathOutOfScope, "access to sensitive system or credential path is blocked", false, map[string]any{"path": cleanPath})
	}

	// Collect active rules for this endpoint and reject out-of-scope paths lexically
	// before touching the filesystem (prevents existence/symlink probing outside allowlist).
	activeRules := make([]store.AgentPathRule, 0, len(rules))
	for _, r := range rules {
		if r.Enabled && r.EndpointID == endpointID {
			activeRules = append(activeRules, r)
		}
	}
	if len(activeRules) > 0 {
		lexicalMatched := false
		for _, r := range activeRules {
			if requireWrite && !strings.Contains(r.OpMask, "w") {
				continue
			}
			prefix := path.Clean(strings.ReplaceAll(r.PathPrefix, "\\", "/"))
			if pathWithinPrefix(filepath.ToSlash(cleanPath), prefix) {
				lexicalMatched = true
				break
			}
		}
		if !lexicalMatched {
			return "", NewError(
				CodePathOutOfScope,
				fmt.Sprintf("path %q is outside configured Agent allowlist for %s", cleanPath, endpointID),
				false,
				map[string]any{"endpointId": endpointID, "path": cleanPath},
			)
		}
	}

	// Resolve canonical path (defending against symlink escapes).
	canonical, symErr := resolveCanonicalPath(ctx, fs, cleanPath, requireWrite)
	if symErr != nil {
		return "", symErr
	}
	if isSensitivePath(filepath.ToSlash(canonical)) {
		return "", NewError(CodePathOutOfScope, "resolved target points to a blocked sensitive path", false, map[string]any{"path": cleanPath})
	}

	// Re-verify canonical resolved path containment against active allowlist rules.
	if len(activeRules) > 0 {
		matched := false
		for _, r := range activeRules {
			if requireWrite && !strings.Contains(r.OpMask, "w") {
				continue
			}
			prefix := path.Clean(strings.ReplaceAll(r.PathPrefix, "\\", "/"))
			resolvedPrefix := prefix
			if fs.Kind() == vfs.EndpointLocal {
				if evalP, err := evalDeepestLocal(filepath.FromSlash(prefix)); err == nil {
					resolvedPrefix = filepath.ToSlash(evalP)
				}
			} else if evalP, evalErr := evalDeepestRemote(ctx, fs, prefix, false); evalErr == nil {
				resolvedPrefix = evalP
			}
			if pathWithinPrefix(filepath.ToSlash(canonical), resolvedPrefix) &&
				pathWithinPrefix(filepath.ToSlash(cleanPath), prefix) {
				matched = true
				break
			}
		}
		if !matched {
			return "", NewError(
				CodePathOutOfScope,
				fmt.Sprintf("path %q is outside configured Agent allowlist for %s", cleanPath, endpointID),
				false,
				map[string]any{"endpointId": endpointID, "path": cleanPath},
			)
		}
	}

	return cleanPath, nil
}

func evalDeepestLocal(p string) (string, error) {
	p = filepath.Clean(p)
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return eval, nil
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{eval}, tail...)
			return filepath.Join(parts...), nil
		}
	}
}

func resolveCanonicalPath(ctx context.Context, fs vfs.FileSystem, cleanPath string, requireWrite bool) (string, *Error) {
	if fs.Kind() == vfs.EndpointLocal {
		// On write, reject any symlink component along the target path.
		if requireWrite {
			if err := rejectLocalSymlinkComponents(cleanPath); err != nil {
				return "", err
			}
		}
		eval, err := evalDeepestLocal(cleanPath)
		if err != nil {
			return "", NewError(CodePathOutOfScope, fmt.Sprintf("resolve local path: %v", err), false, nil)
		}
		return eval, nil
	}

	// Remote SFTP: check symlink components on write and resolve canonical path via RealPath.
	if requireWrite {
		if err := rejectRemoteSymlinkComponents(ctx, fs, cleanPath); err != nil {
			return "", err
		}
	}
	if canonical, err := evalDeepestRemote(ctx, fs, cleanPath, requireWrite); err == nil {
		return canonical, nil
	}
	return "", NewError(CodePathOutOfScope, "unable to canonically resolve remote path", false, map[string]any{"path": cleanPath})
}

// evalDeepestRemote resolves the deepest existing ancestor and appends any
// non-existing tail, preserving canonical containment for create operations.
func evalDeepestRemote(ctx context.Context, fs vfs.FileSystem, cleanPath string, requireWrite bool) (string, error) {
	cur := path.Clean(cleanPath)
	var tail []string
	for {
		if rp, err := fs.RealPath(ctx, cur); err == nil && rp != "" {
			if requireWrite {
				for check := cleanPath; ; check = path.Dir(check) {
					if st, serr := fs.Stat(ctx, check); serr == nil && st.IsSymlink {
						return "", errors.New("remote symlink component")
					}
					if check == cur || check == "/" {
						break
					}
				}
			}
			if len(tail) == 0 {
				return path.Clean(rp), nil
			}
			return path.Clean(path.Join(append([]string{path.Clean(rp)}, tail...)...)), nil
		}
		if st, err := fs.Stat(ctx, cur); err == nil {
			if requireWrite && st.IsSymlink {
				return "", errors.New("remote symlink component")
			}
			return "", errors.New("canonical resolution failed for existing path")
		} else if !errors.Is(err, vfs.ErrNotFound) {
			return "", err
		}
		parent := path.Dir(cur)
		if parent == cur {
			return "", errors.New("no canonical ancestor")
		}
		tail = append([]string{path.Base(cur)}, tail...)
		cur = parent
	}
}

func rejectLocalSymlinkComponents(cleanPath string) *Error {
	cur := cleanPath
	// Check target itself if it already exists.
	if info, err := os.Lstat(cur); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return NewError(CodeSymlinkDenied, fmt.Sprintf("refusing to write through symlink %q", cur), false, map[string]any{"path": cur})
		}
	}
	// Walk ancestors down to root checking Lstat.
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			break
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return NewError(CodeSymlinkDenied, fmt.Sprintf("refusing to write beneath symlink ancestor %q", cur), false, map[string]any{"path": cur})
		}
	}
	return nil
}

func rejectRemoteSymlinkComponents(ctx context.Context, fs vfs.FileSystem, cleanPath string) *Error {
	// Stat in SuoX's SftpFS uses Lstat under the hood and populates IsSymlink.
	if st, err := fs.Stat(ctx, cleanPath); err == nil && st.IsSymlink {
		return NewError(CodeSymlinkDenied, fmt.Sprintf("refusing to write through remote symlink %q", cleanPath), false, map[string]any{"path": cleanPath})
	}
	cur := cleanPath
	for {
		parent := path.Dir(cur)
		if parent == cur || parent == "/" || parent == "." {
			break
		}
		cur = parent
		st, err := fs.Stat(ctx, cur)
		if err != nil {
			if errors.Is(err, vfs.ErrNotFound) {
				continue
			}
			break
		}
		if st.IsSymlink {
			return NewError(CodeSymlinkDenied, fmt.Sprintf("refusing to write beneath remote symlink ancestor %q", cur), false, map[string]any{"path": cur})
		}
	}
	return nil
}
