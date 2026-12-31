package engine

import "github.com/metacubex/mihomo/tunnel/statistic"

// TrafficStats returns cumulative proxied bytes and live connection count
// from mihomo's statistic manager, for host heat/loop diagnostics. A packet
// loop shows up as bytes/connections climbing fast while the user is idle.
func TrafficStats() (uploadBytes, downloadBytes, connections int64) {
	mgr := statistic.DefaultManager
	if mgr == nil {
		return 0, 0, 0
	}
	uploadBytes, downloadBytes = mgr.Total()
	mgr.Range(func(c statistic.Tracker) bool {
		connections++
		return true
	})
	return uploadBytes, downloadBytes, connections
}
