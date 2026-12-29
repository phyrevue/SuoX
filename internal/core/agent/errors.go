package agent

import "fmt"

// Standard structured error codes returned over IPC and MCP.
const (
	CodeGUIRequired              = "gui_required"
	CodeAgentDisabled            = "agent_disabled"
	CodeVaultLocked              = "vault_locked"
	CodeSiteDenied               = "site_denied"
	CodeTierDenied               = "tier_denied"
	CodePathOutOfScope           = "path_out_of_scope"
	CodeSymlinkDenied            = "symlink_denied"
	CodeApprovalDenied           = "approval_denied"
	CodeApprovalTimeout          = "approval_timeout"
	CodeApprovalQueueFull        = "approval_queue_full"
	CodeWindowUnavailable        = "window_unavailable"
	CodeUIUnavailable            = "ui_unavailable"
	CodeConflict                 = "conflict"
	CodeAtomicReplaceUnsupported = "atomic_replace_unsupported"
	CodePayloadTooLarge          = "payload_too_large"
	CodeInvalidRequest           = "invalid_request"
	CodeKilled                   = "killed"
	CodeNotFound                 = "not_found"
	CodeInternalError            = "internal_error"
)

// Error is a machine-readable, structured Agent error.
type Error struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func NewError(code, msg string, retryable bool, details map[string]any) *Error {
	return &Error{
		Code:      code,
		Message:   msg,
		Retryable: retryable,
		Details:   details,
	}
}
