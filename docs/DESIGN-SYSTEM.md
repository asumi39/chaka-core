# Chaka Design System — Obsidian Indigo (V2-2d)

Canonical visual and interaction specification shared across **macOS**, **Windows (WinUI 3)**, **Linux (GTK4 / Libadwaita)**, **Android (Compose)**, and **iOS (SwiftUI)**.

Design intent: **"Less is More" architectural utility.** Flat surfaces separated by crisp 1px hairlines, zero ambient glow or blur halos, color reserved strictly for state and data (`<= 5%` visual budget), and immediate above-the-fold scannability.

---

## 1. Color Tokens

All ink tiers meet **WCAG AA (`>= 4.5:1`)** on both `canvas` (`#0E1320`) and `surface` (`#161D2E`).

| Token | Value | Role |
| --- | --- | --- |
| `surface.canvas` | `#0E1320` | Primary window/popover ground (flat, zero radial glow) |
| `surface.card` | `#161D2E` | Card containers, footer mode track |
| `surface.elevated` | `#1E273C` | Hover fills, active neutral controls, power dial well |
| `border.hairline` | `rgba(255,255,255,0.08)` | 1px card edges, inner row dividers, chart zero baseline |
| `border.strong` | `rgba(255,255,255,0.16)` | Interactive resting outlines, active neutral segment |
| `text.primary` | `#F4F7FC` | Porcelain — status title, active labels, KPI values |
| `text.secondary` | `#A6B2C8` | Muted — subtitles, section labels, unselected controls |
| `text.tertiary` | `#808CA6` | Faint — region headers, timestamps, captions, inline tags |
| `accent.primary` | `#4E77CE` | Cobalt — active proxy state, selected line indicator, quota/activity data |
| `accent.fill` | `#3A60B5` | Deep Cobalt — filled primary buttons with white text (`5.7:1`) |
| `accent.soft` | `rgba(78,119,206,0.14)` | Selected row background tint |
| `accent.tailnet` | `#41D1E0` | Glacier — **strictly reserved for Tailnet bridge state** |
| `accent.tailnetSoft` | `rgba(65,209,224,0.14)` | Active tailnet chip fill |
| `status.ok` | `#47D196` | Latency `< 180 ms`, protected exit verification |
| `status.warn` | `#F3AF4C` | Latency `180–400 ms`, high quota (`>= 85%`), recoverable warning |
| `status.error` | `#F06363` | Timeout, over-quota (`> 100%`), destructive actions, errors |

### One State = One Hue Rule
- **Off**: `text.tertiary` (`#808CA6`) dot, outline Chakana emblem.
- **Proxy active**: `accent.primary` (`#4E77CE`) dot/ring, solid porcelain Chakana emblem.
- **Proxy + Tailnet active**: `accent.tailnet` (`#41D1E0`) dot/ring, porcelain Chakana with flat glacier center dot (no shadow glow).

---

## 2. Geometry & Spacing

- **Corner radii (3 tiers only)**:
  - `radius.card`: `10` (cards, grouped line containers, sheets)
  - `radius.control`: `8` (inputs, buttons, footer controls, segmented track)
  - `radius.pill`: `full` (status dots and progress bar only)
- **Horizontal outer margin**: `14`
- **Vertical section gap**: `8` (desktop window), `6` (compact popover)
- **Row dividers**: `1px` solid `border.hairline`, inset past the leading flag column (`36` on macOS).

---

## 3. Typography Scale

Integer point/sp/px steps only (nothing below `11`). **Tabular numerals (`tabular-nums` / `monospacedDigit`) are mandatory** for quota, percentages, peak labels, dates, latency, and diagnostics.

| Role | Size / Weight | Usage |
| --- | --- | --- |
| `title` | `22 / semibold` (`16` in sheets) | Sign-in wordmark, modal headers |
| `headline` | `15 / semibold` | Connection state, monthly used quota |
| `body` | `13 / medium` (`semibold` selected) | Line names, inputs, primary buttons |
| `meta` | `12 / regular–medium` | Subtitles, section headers (`Tailnet`, `Lines`), footer controls |
| `caption` | `11 / regular` | Region labels, latency, inline tags, peak/expiry captions |

---

## 4. Component Anatomy & Vertical Budget

All platforms render the same six stacked regions inside one unified view:

1. **Integrated Header (`34–36` tall)**
   - Bare status dot (matching tray state hue) + account code. No capsule border.
   - Ghost icon controls on the right (Settings, plus Open Window & Quit in popovers).
2. **Connection Control Deck (`~62` tall)**
   - Horizontal layout (never a bloated centered halo orb): `42` circular Chakana dial + 2-line status (`Connected` + optional glacier tailnet tag / active line + mode label) + live latency & compact Connect/Disconnect button.
3. **Quota & 14-Day Activity Card (`~76–82` tall)**
   - Top row: `used / total`, percentage, refresh icon button.
   - `3pt` flat solid progress bar (`0` width at `0` bytes; turns `warn` at `>= 85%`, `error` at `> 100%`).
   - 14 equal-width vertical columns anchored on a visible `1px` baseline, zero-byte days rendered as faint ticks, interactive hover readout (`MM-DD  X.X GB`), and right-aligned `Peak X.X GB` scale label.
4. **Smart Tailnet Row (`30` empty / `34` populated)**
   - Empty: single inline bar (`Tailnet` · `None connected` · `+ Add`).
   - Populated: inline horizontal chip strip (`Off` + saved profiles with laptop icon for system Tailscale and warning icon when authorization is pending) + `+`.
5. **Lines List (fills remaining height)**
   - Sentence-case header (`Lines` + `Ping`).
   - Region groups (`United States`, `Japan`, `Japan Residential`) with single-line `31–36pt` rows: flag (or `globe` icon), clean title, single optional inline cue (`Relay` / `Residential` / `lock.shield` for encrypted — never duplicate `PQC` badges), right-aligned fixed-width latency column, fixed checkmark slot, and `2.5pt` leading cobalt bar on selection.
6. **Footer Bar (`38–40` tall)**
   - Flat `canvas` with `1px` top hairline.
   - Calm segmented `Smart | Global` track on the left; `TUN` / `System` toggle on the right.

### Above-the-Fold Targets
- **`390×640` macOS Main Window**: all 8 catalog lines across United States + Japan + Japan Residential fit cleanly without scrolling.
- **`360×560` macOS Menu Bar Popover**: United States + Japan (including active JP line) visible without scrolling.

---

## 5. Copy Discipline

- End-user copy contains **zero implementation jargon**:
  - Prefer `This month` / `Resets {date}` over `Monthly UTC usage`.
  - Prefer `All-app routing` / `Active` / `Needs one-time admin approval` over `Privileged daemon`.
  - Prefer `Server URL` over `Headscale`.
  - Prefer `Connection check` / `Protected` / `Direct` over raw RPC terms.
  - Keep `Core` / `Mode` / `Protocol` inside a collapsed `Details` disclosure.
- Destructive actions (`Sign Out`, `Remove Tailnet`, `Remove all-app routing`) always require confirmation.
- Modal sheets always render their own inline errors rather than updating hidden background banners.

---

## 6. Localization

All Chaka clients support three canonical UI locales plus system auto-detection, matching the Chaka web console:

- `system` (default): resolves from OS preferred languages (`zh-Hant` / `zh-TW` / `zh-HK` / `zh-MO` → `zh-Hant`; `zh-Hans` / `zh-CN` / `zh-SG` / bare `zh` → `zh-Hans`; `en*` → `en`; fallback `en`).
- `en`: English (`English`)
- `zh-Hans`: Simplified Chinese (`简体中文`)
- `zh-Hant`: Traditional Chinese (`繁體中文`)

Rules:
- Language names always appear in their own script (`English`, `简体中文`, `繁體中文`); `Follow System` localizes to the active locale.
- All locale tables enforce strict key parity and identical placeholder counts via unit tests.
- Region group labels (`us_direct`, `jp_direct`, `jp_residential`, `cf_relay`, `other`) and protocol subtitles localize client-side from structured backend IDs rather than parsing display text.
- Redundant inline tags (e.g., `Residential` / `家宽` under `Japan Residential` / `日本家宽`) suppress against both raw and localized group headers.

---

## 7. Anti-Patterns (Do Not Reintroduce)

- Blurred radial halos, neon shadows, or ambient background fog.
- Gradient card borders, gradient progress bars, or gradient buttons.
- Fake non-zero progress stubs when usage is `0`.
- Fake live green status dots on unverified screens (e.g., Sign-In).
- Uppercase tracked eyebrow headers (`TAILNET`, `LINES`).
- Redundant metadata repeated as both a badge and subtitle text.
- Unscaled sparklines with no baseline or peak reference.
