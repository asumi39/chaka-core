# Chaka Brand Assets (`brand/`)

Official brand master for **Chaka** (Quechua: *bridge*), locked to **V2-2d · Obsidian Indigo** — a mathematically exact `D4` 8-fold symmetric **rounded dual-ribbon Chakana** in cool satin porcelain over deep slate-indigo (`#1C253B` → `#070A12`).

## Canonical Files

| File | Purpose |
| --- | --- |
| `chaka-app.png` | Official `1024×1024` opaque studio-rendered master icon (EDT 3D porcelain shading, zero banding). |
| `chaka-app.svg` | Infinite-resolution vector master (`1024×1024`). |
| `chaka-mark.svg` | Solid rounded 2-step Chakana mark (`currentColor`, `24×24`). |
| `chaka-tray-off.svg` | Monochrome status icon: **disconnected** (slender rounded outline). |
| `chaka-tray-proxy.svg` | Monochrome status icon: **proxy active** (solid rounded Chakana, hollow portal). |
| `chaka-tray-tailnet.svg` | Monochrome status icon: **proxy + Tailnet active** (solid rounded Chakana, bridge eye lit). |
| `tokens.json` | Palette tokens, geometry metadata, and tray-state semantics. |
| `export_assets.py` | Regenerates rounded tray SVGs and exports platform packs into all 5 sibling client repos. |

## Export to All 5 Client Repositories

```bash
python3 brand/export_assets.py
```

Exports:
- `chaka-macos/Assets/`: `Chaka.icns`, `AppIcon-1024.png`, `Tray/chaka-tray-{off,proxy,tailnet}.svg`
- `chaka-windows/assets/`: `chaka.ico` (16–256px), `tray/chaka-tray-{off,proxy,tailnet}.svg`
- `chaka-linux/assets/icons/`: Freedesktop `hicolor` scalable SVG + 256/512 PNG + `tray/`
- `chaka-android/app/src/main/res/`: Adaptive Icon `ic_launcher_{background,foreground}.xml`, `ic_qs_chaka.xml`, `mipmap-xxxhdpi/ic_launcher.png`
- `chaka-ios/Assets/`: opaque RGB `AppIcon-1024.png` (zero alpha channel)
