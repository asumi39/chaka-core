# chaka-core

Shared Go core, protocol contract (`protocol/v1`), brand assets (`brand/` — **V2-2d · Obsidian Indigo**), and release artifacts for **Chaka** — a "Less is More" proxy client built around the embedded **`MetaCubeX/mihomo` `v1.19.36`** kernel with native multi-tailnet switching (official Tailscale interactive browser OAuth) and first-class Chaka native backend integration.

## Repository Role (Single Source of Truth)

All 5 native client repositories consume `chaka-core`:

| Repository | Platform | Stack | Transport to `chaka-core` |
| --- | --- | --- | --- |
| `chaka-macos` | macOS 14+ | SwiftUI + `MenuBarExtra` | Unix socket JSON-RPC (`chaka-daemon`); `CoreTransport` abstracts future `NEPacketTunnelProvider` upgrade |
| `chaka-windows` | Windows 11 | WinUI 3 + Tray + Service | Named Pipe JSON-RPC (`chaka-daemon`) |
| `chaka-linux` | Linux | Rust + GTK4 / Libadwaita + `systemd` | Unix socket JSON-RPC (`chaka-daemon` with `CAP_NET_ADMIN`) |
| `chaka-android` | Android | Kotlin + Jetpack Compose + `VpnService` | `gomobile` `.aar` (`mobile/`) |
| `chaka-ios` | iOS (reserved) | SwiftUI + `NEPacketTunnelProvider` | `gomobile` `.xcframework` (`mobile/`, 50 MB Jetsam budget) |

## Packages

- `protocol/v1` — Versioned JSON-RPC v1 schema and Go types.
- `sub/` — Chaka native bootstrap/config client, ETag sync, silent `api_base` / `fallback_bases` migration, `subscription-userinfo` quota parser, node grouping, and `/diag/ping` client.
- `overlay/` — Deterministic `asumi.yaml` runtime overlay compiler (switches between system `tailscaled` bypass and embedded `tsnet` + `ts://` MagicDNS).
- `tailscale/` — Mutually exclusive single-active Tailnet manager (`EmbeddedDriver` + desktop `SystemDriver`).
- `engine/` — Unified state controller + live `MihomoKernel` (`v1.19.36`, `-tags with_gvisor` required for gVisor TUN and native `type: tailscale`).
- `ipc/` — Line-delimited JSON-RPC v1 server over Unix domain socket.
- `cmd/chaka-daemon/` — Local daemon entrypoint (defaults to live `mihomo`; pass `--stub` for UI/IPC testing without network changes).
- `mobile/` — `gomobile`-compatible FFI entrypoint with iOS memory guards (`debug.SetMemoryLimit`, `debug.SetGCPercent`).
- `brand/` — Official V2-2d Chakana masters, rounded 3-state tray SVGs, tokens, and `export_assets.py`.

## Build & Test

> `-tags with_gvisor` is required to enable `mihomo` gVisor TUN and native `type: tailscale` + `ts://` MagicDNS.

```bash
make test          # go test -tags with_gvisor -v ./...
make build         # CGO_ENABLED=0 go build -tags with_gvisor -trimpath -o bin/chaka-daemon ./cmd/chaka-daemon
make export-brand  # regenerate rounded tray SVGs and export icons to all 5 client repos
```
