# Chaka Brand Assets (`brand/`)

Canonical visual source of truth for **Chaka** (Quechua: *bridge*), built on a 2-step **Chakana** (Andean stepped cross) archetype with strict 8-fold dihedral (`D4`) symmetry on a `24×24` integer grid.

## Canonical Vectors

| File | Purpose |
| --- | --- |
| `chaka-mark.svg` | Solid 2-step Chakana master mark (`currentColor`, `24×24`). |
| `chaka-tray-off.svg` | Monochrome status icon: **disconnected** (stroke-only). |
| `chaka-tray-proxy.svg` | Monochrome status icon: **proxy active** (solid with hollow center void). |
| `chaka-tray-tailnet.svg` | Monochrome status icon: **proxy + Tailnet active** (solid with lit center bridge eye). |
| `chaka-app-geometric.svg` | Geometric obsidian + warm-ivory rounded-square master app icon (`1024×1024`). |
| `tokens.json` | Color tokens, grid geometry, and tray-state semantics. |
| `concepts/` | AI-generated visual style explorations (A–E) awaiting final direction selection. |

## Three-State Tray Encoding (Zero Badges)

Instead of adding red dots, text badges, or multiple colors to tiny 16–22 px menu bar / system tray icons, state is encoded directly in the geometry:

- `off`: hollow stroke outline.
- `proxy`: filled silhouette, empty center void.
- `proxy_tailnet`: filled silhouette, center void dot lit.

## Per-Platform Export Targets

Once the final App Icon concept is locked, export scripts will derive:
- **macOS (`chaka-macos`)**: `AppIcon.icns` + template PNG/SVG menu bar icons.
- **Windows (`chaka-windows`)**: multi-resolution `chaka.ico` + DPI-scaled tray icons.
- **Linux (`chaka-linux`)**: Freedesktop `hicolor` SVG + PNG sizes + StatusNotifier icons.
- **Android (`chaka-android`)**: Adaptive Icon (foreground/background layers) + monochrome notification & QS tile icon.
- **iOS (`chaka-ios`)**: opaque `1024×1024` master + dark/tinted variants.
