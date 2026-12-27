//go:build !with_gvisor

package engine

import "fmt"

// MihomoVersion identifies the pinned embedded MetaCubeX/mihomo core.
const MihomoVersion = "v1.19.36"

// NewMihomoKernel returns an error when built without `-tags with_gvisor`.
func NewMihomoKernel(homeDir string) (Kernel, error) {
	return nil, fmt.Errorf("live mihomo kernel requires build tag -tags with_gvisor")
}
