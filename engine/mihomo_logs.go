//go:build with_gvisor

package engine

import (
	"strings"
	"sync"

	"github.com/asumi39/chaka-core/diaglog"
	mlog "github.com/metacubex/mihomo/log"
)

// StartMihomoLogBridge subscribes to mihomo's log observable and forwards events
// into store without mutating mihomo's unsynchronized global log level.
func StartMihomoLogBridge(store *diaglog.Store) func() {
	if store == nil {
		return func() {}
	}
	sub := mlog.Subscribe()
	var (
		wg   sync.WaitGroup
		once sync.Once
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range sub {
			if strings.HasPrefix(ev.Payload, "chaka:tun-check:") {
				continue
			}
			var lvl string
			switch ev.LogLevel {
			case mlog.DEBUG:
				lvl = diaglog.LevelDebug
			case mlog.INFO:
				lvl = diaglog.LevelInfo
			case mlog.WARNING:
				lvl = diaglog.LevelWarn
			case mlog.ERROR:
				lvl = diaglog.LevelError
			default:
				lvl = diaglog.LevelInfo
			}
			store.Append(lvl, "mihomo", ev.Payload)
		}
	}()
	return func() {
		once.Do(func() {
			mlog.UnSubscribe(sub)
			wg.Wait()
		})
	}
}
