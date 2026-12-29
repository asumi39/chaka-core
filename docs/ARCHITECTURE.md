# Chaka Architecture

## 1. Design Philosophy: Less is More

All networking logic, subscription parsing, YAML overlay compilation, Tailnet lifecycle management, diagnostics, and state machines live inside **`chaka-core`**. Native UI clients stay thin: one main control surface (power switch + monthly quota bar, grouped node selector, single-tap Tailnet switcher) plus a minimal settings view.

## 2. Six-Repository Topology & SSOT

- **`chaka-core`** (this repo) is the single source of truth for:
  - `protocol/v1/` — versioned IPC / FFI contract (`"1.0"`).
  - `brand/` — canonical 2-step Chakana SVGs, tray states, color tokens, and icon concepts.
  - Compiled deliverables: desktop `chaka-daemon` binaries, Android `ChakaCore.aar`, iOS `ChakaCore.xcframework`.
- Platform repositories (`chaka-macos`, `chaka-windows`, `chaka-linux`, `chaka-android`, `chaka-ios`) never duplicate overlay logic or subscription rules; they render `StateSnapshot` and invoke `protocol/v1` methods.

## 3. Hybrid Tailscale & Mutual Exclusion

Chaka models every Tailnet as a `TailnetProfile` and guarantees **at most one active Tailnet** at any time:

- **`EmbeddedDriver` (`driver: "embedded"`)** — available on all platforms (the only driver on Android and iOS). Uses `mihomo` native `type: tailscale` (`tsnet` userspace netstack) and `ts://<name>` MagicDNS resolution. Each profile stores identity keys and netmap cache in an isolated directory (`<dataDir>/tailnets/<id>/`). Supports official Tailscale (OAuth or AuthKey) and Headscale (`control-url`).
- **`SystemDriver` (`driver: "system"`)** — optional desktop-only mode when host `tailscaled` is detected. Discovers profiles via `tailscale switch --list` / `tailscale status --json` and switches profiles without duplicating a `tsnet` node. Preserves inbound connections, Tailscale SSH, and Taildrop.

Switching from Tailnet A to Tailnet B strictly executes: stop A → start/select B → recompile overlay → atomic `mihomo` reload. This eliminates MagicDNS collisions, overlapping subnet routes, and multi-`tsnet` memory spikes.

## 4. Deterministic Overlay for Chaka Backend Configs

The Chaka backend Clash YAML ships safe bypass defaults for third-party Clash clients running alongside external `tailscaled`. `overlay.Compile` transforms the base YAML locally at runtime without breaking any third-party client compatibility:

| Active Tailnet State | `tun.route-exclude-address` | `dns.nameserver-policy["+.ts.net"]` | Tailnet CIDR Rules | `proxies` Injection |
| --- | --- | --- | --- | --- |
| Off or `driver: "system"` | Keeps `100.64.0.0/10` & `fd7a:115c:a1e0::/48` | Keeps `100.100.100.100` | Keeps `DIRECT` | None |
| `driver: "embedded"` | Removes `100.64.0.0/10` & `fd7a:115c:a1e0::/48` | Rewrites to `ts://<proxyName>` | Rewrites to `<proxyName>` + injects `DOMAIN-SUFFIX,ts.net` and profile subnets | Injects single `type: tailscale` outbound |

## 5. Chaka Native Backend Integration

- Zero hardcoded backend domains: clients onboard via `chaka://auth?base=<origin>&token=<token>` links or explicit subscription URLs carrying the server origin.
- Native endpoints:
  - `GET /sub/<token>/chaka/bootstrap` — returns user metadata, structured node groups, config ETag, and optional `api_base` / `fallback_bases` for silent domain migration.
  - `GET /sub/<token>/chaka/config` — fetches Clash YAML with `User-Agent: Chaka/0.1.0 (<os>) mihomo/1.19.36`, `If-None-Match` ETag caching, and `subscription-userinfo` quota headers.
  - `GET /sub/<token>/diag/ping` — quick connection and exit-IP health check.
- Supports HTTP `308` permanent redirects, probe-before-commit `api_base` migration, and automatic failover across `fallback_bases`.

## 6. Platform Transport & Upgrade Paths

- **macOS (`chaka-macos`)**: Ships initially with System Proxy + `chaka-daemon` (for TUN without requiring a paid Apple Developer account). UI consumes a `CoreTransport` protocol so upgrading to `NEPacketTunnelProvider` System Extension later requires zero SwiftUI changes.
- **Linux (`chaka-linux`)**: Ships with `systemd` unit granting `AmbientCapabilities=CAP_NET_ADMIN CAP_NET_BIND_SERVICE` and `User=chaka`, keeping the GUI unprivileged and talking over `/run/chaka/chaka.sock`.
- **Windows (`chaka-windows`)**: Talks to `chaka-daemon` Windows Service over a restricted Named Pipe.
- **Android (`chaka-android`)**: Embeds `ChakaCore.aar` inside `VpnService`; passes `tunFd` and app-private storage directory into `mobile.Init`.
- **iOS (`chaka-ios`, reserved)**: Strictly adheres to five Day-1 invariants:
  1. Process isolation: Go core runs solely inside `NEPacketTunnelProvider`, never in the UI process.
  2. Memory guard: `mobile.ConfigureMobileMemory` enforces `debug.SetMemoryLimit` and `debug.SetGCPercent(10)` to stay under Apple's 50 MB Jetsam ceiling.
  3. Injected container path: Core never hardcodes global paths; host passes App Group container URL.
  4. Single-active Tailnet + binary `.mrs` rulesets (Phase B).
  5. File-descriptor TUN interface handoff (`tunFd`).
