package tailscale

import (
	"context"
	"fmt"
	"strings"
)

// OfficialControlURL is the default official Tailscale coordination server.
const OfficialControlURL = "https://controlplane.tailscale.com"

// ValidateOfficialControlURL ensures only official Tailscale is used by default.
func ValidateOfficialControlURL(raw string) error {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" || strings.EqualFold(trimmed, OfficialControlURL) {
		return nil
	}
	return fmt.Errorf("only official Tailscale is supported by default")
}

// LoginRequest describes a single interactive OAuth login session for an embedded profile.
type LoginRequest struct {
	ProfileID string
	StateDir  string
	Hostname  string
	ProxyAddr string
}

// LoginResult carries metadata resolved once interactive OAuth succeeds.
type LoginResult struct {
	TailnetName string
	IPs         []string
}

// LoginCallbacks receives asynchronous progress updates during browser OAuth.
type LoginCallbacks struct {
	OnAuthURL func(url string)
	OnStatus  func(status string)
}

// LoginDriver abstracts the interactive tsnet browser OAuth flow for testability.
type LoginDriver interface {
	RunInteractiveLogin(ctx context.Context, req LoginRequest, cb LoginCallbacks) (LoginResult, error)
}
