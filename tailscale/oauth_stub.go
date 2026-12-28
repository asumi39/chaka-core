//go:build !with_gvisor

package tailscale

import (
	"context"
	"fmt"
)

type stubLoginDriver struct{}

func defaultLoginDriver() LoginDriver {
	return stubLoginDriver{}
}

func (stubLoginDriver) RunInteractiveLogin(context.Context, LoginRequest, LoginCallbacks) (LoginResult, error) {
	return LoginResult{}, fmt.Errorf("interactive Tailscale OAuth requires the full tsnet build (-tags with_gvisor)")
}
