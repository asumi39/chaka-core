# Chaka Protocol v1 (`protocol/v1`)

Version: `"1.0"`

Transport:
- **Desktop (`chaka-daemon`)**: Newline-delimited JSON-RPC over Unix Domain Socket (macOS/Linux) or Named Pipe (Windows).
- **Mobile (`mobile.Call`)**: Same JSON request/response envelope passed across the `gomobile` boundary as UTF-8 strings.

## Request Envelope

```json
{
  "id": "req-1",
  "version": "1.0",
  "method": "proxy.connect",
  "params": {}
}
```

## Response Envelope

```json
{
  "id": "req-1",
  "version": "1.0",
  "result": {},
  "error": null
}
```

On failure, `error` is `{ "code": "...", "message": "..." }` and `result` is omitted.

## Methods

| Method | Params | Result | Notes |
| --- | --- | --- | --- |
| `core.version` | `{}` | `VersionInfo` | Core version, protocol version, min `mihomo` version |
| `core.shutdown` | `{}` | `{ ok: true }` | Stops background loops, disconnects synchronously, cleans proxy/DNS, and exits |
| `state.get` | `{}` | `StateSnapshot` | Current unified snapshot including `trayState` |
| `state.subscribe` | `{}` | stream of `StateSnapshot` | Desktop push stream (optional; clients may also poll) |
| `account.bind` | `BindAccountParams` | `StateSnapshot` | Accepts `/sub/<token>`, `/sub/<token>/asumi.yaml`, `asumi://bind?...`, or raw token |
| `account.refresh` | `{}` | `StateSnapshot` | Refreshes subscription YAML and quota |
| `account.unbind` | `{}` | `StateSnapshot` | Clears stored token and stops proxy |
| `proxy.connect` | `{}` | `StateSnapshot` | Compiles overlay and starts kernel |
| `proxy.disconnect` | `{}` | `StateSnapshot` | Stops kernel |
| `proxy.setMode` | `SetModeParams` | `StateSnapshot` | `mode`: `"rule"` \| `"global"`; optional `tunnelMode`: `"system_proxy"` \| `"tun"` |
| `proxy.selectNode` | `SelectNodeParams` | `StateSnapshot` | Selects active node inside group (default `"PROXY"`) |
| `proxy.testDelays` | `TestDelaysParams` | `DelayReport` | Tests latency across nodes in ms (`-1` = timeout/error) |
| `network.reconcile` | `{}` | `StateSnapshot` | Refreshes DNS caches after underlying network transitions without tearing down TUN |
| `tailnet.list` | `{}` | `TailnetListResult` | Lists embedded + discovered desktop system profiles |
| `tailnet.addEmbedded` | `AddEmbeddedTailnetParams` | `TailnetProfile` | Adds isolated `tsnet` profile |
| `tailnet.startLogin` | `StartTailnetLoginParams` | `TailnetProfile` | Starts official Tailscale browser OAuth login for an embedded `tsnet` profile |
| `tailnet.cancelLogin` | `TailnetIDParams` | `StateSnapshot` | Cancels an in-progress Tailscale browser OAuth login |
| `tailnet.remove` | `TailnetIDParams` | `TailnetListResult` | Removes embedded profile (disconnects first if active) |
| `tailnet.switch` | `TailnetIDParams` | `StateSnapshot` | Mutually exclusive switch; reloads overlay atomically |
| `tailnet.disconnect` | `{}` | `StateSnapshot` | Deactivates current Tailnet |
| `tailnet.setOptions` | `TailnetOptionsParams` | `TailnetProfile` | Updates `acceptRoutes`, `exitNode`, `exitNodeAllowLanAccess`, `subnetRoutes` |
| `diag.run` | `{}` | `DiagResult` | Calls `/sub/<token>/diag/ping` and records RTT + exit IP check |
| `update.check` | `CheckUpdateParams` | `UpdateInfo` | Checks live backend update feed / GitHub Releases for client updates |
| `update.setConfig` | `SetUpdateConfigParams` | `UpdateInfo` | Toggles automatic background update checks |
| `logs.tail` | `LogsTailParams` | `LogsResult` | Returns redacted real-time ring-buffer logs (including remote helper logs) plus `RuntimeStats` |
| `logs.clear` | `{}` | `{ ok: true }` | Clears buffered diagnostic log entries while keeping sequence numbers monotonic |
| `logs.setLevel` | `LogsSetLevelParams` | `{ logLevel: string }` | Sets minimum captured log level (`debug` \| `info` \| `warn` \| `error`) atomically |

## Tray State Semantics

`StateSnapshot.trayState` directly maps to `brand/chaka-tray-*.svg`:

- `"off"` → `chaka-tray-off.svg` (disconnected)
- `"proxy"` → `chaka-tray-proxy.svg` (proxy connected, no active Tailnet)
- `"proxy_tailnet"` → `chaka-tray-tailnet.svg` (proxy connected and Tailnet active)
