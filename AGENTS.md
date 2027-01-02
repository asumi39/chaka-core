# AGENTS.md — chaka-core · Agent Handoff Handbook

`chaka-core` is the shared Go daemon, proxy engine, Tailscale manager, runtime bootstrap/sync client, and update checker backing all **Chaka** clients (`protocol/v1`, embedded `MetaCubeX/mihomo v1.19.36`, `sing-tun@v0.4.30`).

> Any AI agent taking over this repository should read this file, [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), [`docs/DESIGN-SYSTEM.md`](docs/DESIGN-SYSTEM.md), and [`protocol/v1/SPEC.md`](protocol/v1/SPEC.md) first. No prior chat history is required.

## Ecosystem Map

| Repository | Visibility | Stack | Status |
| --- | --- | --- | --- |
| `asumi39/chaka-core` | Public (MIT) | Go 1.24 · `mihomo v1.19.36` · `sing-tun@v0.4.30` | **Production · `v0.2.0`** |
| `asumi39/chaka-macos` | Public (MIT) | SwiftPM · SwiftUI · AppKit · WKWebView | **Production · `v0.1.4` (`main`)** |
| `asumi39/chaka-windows` | Public (MIT) | .NET 8 · WinUI 3 (`ARM64` + `x64`) · WebView2 · Inno Setup 6 | **Preview · `v0.1.2`** |
| `asumi39/chaka-linux` | Public (MIT) | Rust · GTK4 / Libadwaita · systemd | Scaffold |
| `asumi39/chaka-android` | Public (MIT) | Kotlin · Jetpack Compose · VpnService | **Preview · `v0.1.1`** |
| `asumi39/chaka-ios` | Public (MIT) | SwiftUI · `NEPacketTunnelProvider` | **Preview · `v0.1.9`** |

## Shared Product Principles & Non-Negotiable Invariants

- **"Less is More" minimalism**: Minimal chrome, high signal, zero redundant controls or manual override knobs.
- **V2-2d Obsidian Indigo design system**: Canvas `#0E1320`, surface `#161E31`, accent `#7B9CFF`, Chakana emblem, and intentional country flag emojis (preserve flags; they are not clutter).
- **Versioning policy**: Major/minor bumps (`X.Y.0`) are full-stack feature updates synchronized across all repositories; patch bumps (`X.Y.Z`) are per-repo bug fixes and do **not** bump unrelated repositories. Client CI / `build-core.sh` checks validate major.minor (`X.Y.*`) compatibility against `chaka-core`.
- **Zero hardcoded service domains**: Never embed private backend hostnames, IPs, or tokens anywhere in public code, tests, docs, or release notes. All endpoints, sync intervals, update feed URLs, minimum versions, and optional H5 announcement popups come from the backend live runtime JSON. Do not add manual update-source override UI.
- **Decoupled control plane vs. privileged TUN helper**:
  - The user-space daemon (`chaka-daemon`) owns config, Tailscale, runtime JSON sync, update checks, and UI IPC (`chaka.sock` on Unix, `\\.\pipe\chaka-core` on Windows).
  - The privileged helper (`chaka-daemon --kernel-helper`) owns ONLY the TUN interface and elevated DNS flush (`/var/run/chaka-kernel.sock` on Unix, `\\.\pipe\chaka-kernel` on Windows SCM `ChakaKernelHelper`).
  - **Helper staleness rule**: Judge whether the privileged helper needs a UAC/admin upgrade **exclusively** by explicit semantic versions `(ProtocolVersion, HelperVersion, MihomoVersion)` — **never** by whole-binary `BinarySHA256`. User-space `chaka-daemon` refreshes silently on `BinarySHA256` mismatch.
- **Official Tailscale browser OAuth**: Default to official Tailscale with single-active multi-tailnet switching (mutually exclusive `tsnet` stacks to save memory and prevent route conflicts).
- **4-tier HTTPS latency color scale**:
  - `< 300 ms`: green `#3ECF8E`
  - `300–699 ms`: amber `#F0B429`
  - `700–1199 ms`: warm orange `#F0883E`
  - `>= 1200 ms` / timeout: red `#EF7A82`
- **Trilingual UI parity**: Clients support `en`, `zh-Hans`, and `zh-Hant` with automated key-set parity tests.
- **Clean synchronous teardown**: On disconnect or quit, invoke `core.shutdown` synchronously, stop listeners/TUN, disable system proxy (including untracked loopback leftovers on Chaka's proxy port), and flush OS DNS cache.
- **Cross-platform release hygiene**: Write `SHA256SUMS.txt` with **LF** line endings (never CRLF) and run verification scripts with `set -euo pipefail`.

## Architecture & Key Files

- `cmd/chaka-daemon/`: Daemon entrypoint (`main.go`) plus Windows SCM service host (`service_windows.go`, `service_other.go`) for `ChakaKernelHelper`.
- `protocol/v1/`: Stable client-daemon JSON-RPC contract (`types.go`, `SPEC.md`). Includes `VersionInfo.{BinarySHA256,PID}`, `StateSnapshot.Helper`, `core.shutdown`, and `UpdateInfo`.
- `kernelrpc/`: Frozen privileged helper RPC (`ProtocolVersion = "1.0"`, `HelperVersion = "1.4"`, owner-PID watchdog `watch_windows.go`/`watch_other.go`):
  - `protocol.go`, `server.go`, `client.go` (includes `kernel.logs` and `kernel.setLogLevel`)
  - Dual transport: `transport_unix.go` (`AF_UNIX`) and `transport_windows.go` (Named Pipe via `go-winio`)
  - Privilege check: `priv_unix.go`, `priv_linux.go` (root or `CAP_NET_ADMIN` in `/proc/self/status`), and `priv_windows.go` (`IsElevated()`)
  - OS DNS cache flush: `dns_darwin.go` (`dscacheutil -flushcache` + root `killall -HUP mDNSResponder`), `dns_linux.go` (`resolvectl flush-caches`), `dns_windows.go` (`dnsapi.dll` `DnsFlushResolverCache`), `dns_other.go`
- `diaglog/`: Bounded, secret-redacting ring buffer (`Store`, `Redact`, `StdLogWriter`) with lock-free atomic level filtering (never mutating mihomo's global log level).
- `engine/`:
  - `engine.go`, `storage.go`, `update.go`, `logs.go`: Core orchestration, persistence, periodic runtime sync, update state, `LogsTail`/`LogsClear`/`SetLogLevel`, and `RuntimeStats`.
  - `hybrid_kernel.go`: Delegates privileged TUN operations and remote helper log pulls to `kernelrpc` while keeping control plane unprivileged.
  - `mihomo_kernel.go` / `mihomo_kernel_stub.go` / `mihomo_logs.go`: Embedded `mihomo` lifecycle and safe log bridge (`with_gvisor` build tag).
- `ipc/`: Client-facing JSON-RPC server (`server.go`, `transport_unix.go`, `transport_windows.go`) including `logs.tail`, `logs.clear`, `logs.setLevel`.
- `sysproxy/`: System proxy management (`sysproxy_darwin.go` via `networksetup` across all enabled services with bypass clearing, `sysproxy_linux.go` via GNOME `gsettings` and KDE `kwriteconfig6`/`kwriteconfig5` + D-Bus reload, `sysproxy_windows.go` via WinINet `INTERNET_OPTION_PER_CONNECTION_OPTION` + `ProxyServer`/`ProxyOverride` cleanup, `sysproxy_other.go`).
- `tailscale/`: Official Tailscale OAuth driver (`oauth.go`, `oauth_driver.go`, `oauth_stub.go`), multi-tailnet manager (`manager.go`), and optional system `tailscaled` detection (`system.go`).
- `sub/`: Bootstrap, runtime JSON fetch, fallback origin handling, and HTTP 426 minimum-version handling (`client.go`).
- `updater/`: Semver comparison (`semver.go`) and manifest / GitHub Releases checker (`checker.go`). Prefers `.zip` on `darwin`/`windows`, matches arch tokens (`amd64`/`arm64`), and resolves per-asset checksums from `SHA256SUMS.txt`.
- `overlay/`: Proxy overlay & routing rules (`overlay.go`).
- `mobile/`: `gomobile` entrypoint (`mobile.go`) for Android `.aar` / iOS `.xcframework`, including `ConfigureMobileMemory(36)` (`GOGC=50`, `GOMAXPROCS<=2` on iOS), `FreeOSMemory()` on `Stop()`/`Shutdown()`, mobile `diaglog.Store` (`400`/`warn`), and `RuntimeStatsJSON()` diagnostics export.
- `brand/`: V2-2d SVG sources, `tokens.json`, and `export_assets.py`.

## Build, Test & Cross-Compile Commands

```bash
set -euo pipefail

# Vet and full race-detector test suite (with gVisor TUN stack)
go vet -tags with_gvisor ./...
go test -race -count=1 -tags with_gvisor ./...
go test -race -count=1 ./...

# Host binary (macOS/Linux)
go build -tags with_gvisor -trimpath -ldflags "-s -w" -o bin/chaka-daemon ./cmd/chaka-daemon

# Zero-CGO Windows cross-compiles (sing-tun@v0.4.30 embeds wintun.dll for both amd64 & arm64)
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -tags with_gvisor -trimpath -ldflags "-s -w -H=windowsgui" -o bin/chaka-daemon-windows-amd64.exe ./cmd/chaka-daemon
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -tags with_gvisor -trimpath -ldflags "-s -w -H=windowsgui" -o bin/chaka-daemon-windows-arm64.exe ./cmd/chaka-daemon
```

## Known Pitfalls & Lessons Learned

1. **Never call `hub.ApplyConfig(idle)` in `MihomoKernel.Stop()`**: It mutates mihomo's global log level concurrently and triggers data races. Directly close `route`, `dns`, `HTTP/SOCKS/Mixed` listeners and call `ReCreateTun(LC.Tun{Enable: false})` via `releaseListeners()`, then flush OS DNS cache.
2. **Never call `mlog.SetLevel()` dynamically**: mihomo's global `log.level` is unsynchronized; gate log capture atomically inside `diaglog.Store`.
3. **Lock ordering for Proxy Guard vs. `Disconnect()`**: Always serialize under `sysProxyMu` with lock order `sysProxyMu -> mu` so Proxy Guard can never re-enable system proxy while disconnecting or shutting down.
4. **Always clear untracked loopback proxy entries on disable**: `DarwinManager.Disable()` and `LinuxManager.Disable()` also clear active interfaces/DE settings pointing at Chaka's proxy port (`127.0.0.1:7893`) without disturbing unrelated ports (e.g. `7890`).
5. **macOS `AF_UNIX` 104-byte socket path limit**: `t.TempDir()` is too long on macOS; use `os.MkdirTemp("/tmp", "ck-*")` in socket tests.
6. **Never pipe `go test` into `grep` without `set -euo pipefail`**: Doing so masks test failures and race detector exits.
7. **Do not bump `kernelrpc.HelperVersion` for UI-only or control-plane changes**: Only bump `HelperVersion` (currently `"1.4"`) when the privileged helper binary's behavior or RPC contract actually changes.
8. **`sing-tun@v0.4.30` embeds `wintun.dll` for both `amd64` and `arm64`**: No external `wintun.dll` needs to be shipped with Windows builds.

## Current Status & Next Steps

- **HEAD status**: `v0.2.0` feature release — adds `diaglog` secret-redacting ring buffer, safe `mihomo` log bridge, `logs.tail`/`logs.clear`/`logs.setLevel` RPCs with live `RuntimeStats`, privileged helper `kernel.logs`/`kernel.setLogLevel` (`HelperVersion = "1.4"`), Linux desktop `sysproxy` (GNOME + KDE), Linux `resolvectl` DNS cache flush, and Linux `CAP_NET_ADMIN` detection.
- **Next steps**:
  - Sync all five native clients (`chaka-macos`, `chaka-windows`, `chaka-android`, `chaka-ios`, `chaka-linux`) to `v0.2.0` with hidden real-time debug log consoles and full Linux parity.
