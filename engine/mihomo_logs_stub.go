//go:build !with_gvisor

package engine

import "github.com/asumi39/chaka-core/diaglog"

// StartMihomoLogBridge is a no-op when built without `-tags with_gvisor`.
func StartMihomoLogBridge(store *diaglog.Store) func() {
	return func() {}
}
