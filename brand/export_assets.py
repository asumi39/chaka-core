#!/usr/bin/env python3
"""Generate Chaka's rounded Chakana tray SVGs and export native icon packs
from `chaka-core/brand/` into all 5 sibling client repositories.
"""

import math
import os
import shutil
import subprocess
import tempfile
from PIL import Image, ImageDraw

BRAND_DIR = os.path.dirname(os.path.abspath(__file__))
CHAKA_ROOT = os.path.abspath(os.path.join(BRAND_DIR, "..", ".."))
APP_PNG = os.path.join(BRAND_DIR, "chaka-app.png")
APP_SVG = os.path.join(BRAND_DIR, "chaka-app.svg")


def rounded_polygon_path(pts, radius):
    """Build SVG path with exact tangent circular fillets at every vertex."""
    n = len(pts)
    parts = []
    for i in range(n):
        p_prev = pts[(i - 1) % n]
        p_curr = pts[i]
        p_next = pts[(i + 1) % n]

        v1x, v1y = p_prev[0] - p_curr[0], p_prev[1] - p_curr[1]
        v2x, v2y = p_next[0] - p_curr[0], p_next[1] - p_curr[1]
        l1 = math.hypot(v1x, v1y)
        l2 = math.hypot(v2x, v2y)
        u1x, u1y = v1x / l1, v1y / l1
        u2x, u2y = v2x / l2, v2y / l2

        dot = max(-1.0, min(1.0, u1x * u2x + u1y * u2y))
        theta = math.acos(dot)
        r = min(radius, l1 * 0.48, l2 * 0.48)
        setback = r / max(0.01, math.tan(theta / 2.0))
        max_sb = min(l1, l2) * 0.49
        if setback > max_sb:
            setback = max_sb
            r = setback * math.tan(theta / 2.0)

        a = (p_curr[0] + u1x * setback, p_curr[1] + u1y * setback)
        b = (p_curr[0] + u2x * setback, p_curr[1] + u2y * setback)
        cross = u1x * u2y - u1y * u2x
        sweep = 0 if cross > 0 else 1

        if i == 0:
            parts.append(f"M{a[0]:.2f} {a[1]:.2f}")
        else:
            parts.append(f"L{a[0]:.2f} {a[1]:.2f}")
        parts.append(f"A{r:.2f} {r:.2f} 0 0 {sweep} {b[0]:.2f} {b[1]:.2f}")
    parts.append("Z")
    return " ".join(parts)


def chakana_vertices(cx, cy, a, s):
    m = a + s
    h = a + 2 * s
    raw = [
        (-a, -h), (a, -h),
        (a, -m), (m, -m),
        (m, -a), (h, -a),
        (h, a), (m, a),
        (m, m), (a, m),
        (a, h), (-a, h),
        (-a, m), (-m, m),
        (-m, a), (-h, a),
        (-h, -a), (-m, -a),
        (-m, -m), (-a, -m),
    ]
    return [(cx + x, cy + y) for x, y in raw]


def rounded_square_path(cx, cy, half, r):
    return rounded_polygon_path([
        (cx - half, cy - half),
        (cx + half, cy - half),
        (cx + half, cy + half),
        (cx - half, cy + half),
    ], r)


def write_text(path, content):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(content)


def generate_brand_svgs():
    # 24x24 rounded Chakana geometry matching V2-2d visual DNA
    outer_stroke = rounded_polygon_path(chakana_vertices(12.0, 12.0, a=3.0, s=3.3), radius=1.2)
    inner_stroke = rounded_square_path(12.0, 12.0, half=3.4, r=1.25)

    solid_outer = rounded_polygon_path(chakana_vertices(12.0, 12.0, a=3.6, s=3.3), radius=1.3)
    solid_hole = rounded_square_path(12.0, 12.0, half=3.3, r=1.15)

    write_text(
        os.path.join(BRAND_DIR, "chaka-mark.svg"),
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="currentColor">\n'
        f'  <!-- Chaka canonical rounded 2-step Chakana mark (V2-2d DNA, D4 symmetric) -->\n'
        f'  <path fill-rule="evenodd" d="{solid_outer} {solid_hole}"/>\n'
        f'</svg>\n',
    )
    write_text(
        os.path.join(BRAND_DIR, "chaka-tray-off.svg"),
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round">\n'
        f'  <!-- Tray state: off (disconnected) -->\n'
        f'  <path d="{outer_stroke}"/>\n'
        f'  <path d="{inner_stroke}"/>\n'
        f'</svg>\n',
    )
    write_text(
        os.path.join(BRAND_DIR, "chaka-tray-proxy.svg"),
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="currentColor">\n'
        f'  <!-- Tray state: proxy (proxy connected, tailnet inactive) -->\n'
        f'  <path fill-rule="evenodd" d="{solid_outer} {solid_hole}"/>\n'
        f'</svg>\n',
    )
    write_text(
        os.path.join(BRAND_DIR, "chaka-tray-tailnet.svg"),
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="currentColor">\n'
        f'  <!-- Tray state: proxy_tailnet (proxy + tailnet active; center bridge eye lit) -->\n'
        f'  <path fill-rule="evenodd" d="{solid_outer} {solid_hole}"/>\n'
        f'  <circle cx="12" cy="12" r="2.0"/>\n'
        f'</svg>\n',
    )
    return solid_outer, solid_hole


def squircle_rgba(img_rgb, size):
    """Apply Apple continuous-curvature rounded-square alpha mask."""
    ss = size * 2
    mask = Image.new("L", (ss, ss), 0)
    ImageDraw.Draw(mask).rounded_rectangle(
        (0, 0, ss - 1, ss - 1), radius=int(ss * 0.2237), fill=255
    )
    mask = mask.resize((size, size), Image.Resampling.LANCZOS)
    rgba = img_rgb.resize((size, size), Image.Resampling.LANCZOS).convert("RGBA")
    rgba.putalpha(mask)
    return rgba


def copy_tray(dst_dir):
    os.makedirs(dst_dir, exist_ok=True)
    for name in ("chaka-tray-off.svg", "chaka-tray-proxy.svg", "chaka-tray-tailnet.svg"):
        shutil.copy2(os.path.join(BRAND_DIR, name), os.path.join(dst_dir, name))


def export_macos(master_rgb):
    assets = os.path.join(CHAKA_ROOT, "chaka-macos", "Assets")
    os.makedirs(assets, exist_ok=True)
    # 1024px squircle preview PNG + opaque asset
    master_rgb.resize((1024, 1024), Image.Resampling.LANCZOS).save(
        os.path.join(assets, "AppIcon-1024.png"), "PNG", optimize=True
    )
    # Build .icns via macOS iconutil with standard HIG padding inside 1024 canvas
    with tempfile.TemporaryDirectory() as tmp:
        iconset = os.path.join(tmp, "Chaka.iconset")
        os.makedirs(iconset)
        # macOS dock icons inset artwork ~824/1024 inside transparent canvas
        padded = Image.new("RGBA", (1024, 1024), (0, 0, 0, 0))
        inner = squircle_rgba(master_rgb, 824)
        padded.paste(inner, (100, 100), inner)

        specs = [
            ("icon_16x16.png", 16),
            ("icon_16x16@2x.png", 32),
            ("icon_32x32.png", 32),
            ("icon_32x32@2x.png", 64),
            ("icon_128x128.png", 128),
            ("icon_128x128@2x.png", 256),
            ("icon_256x256.png", 256),
            ("icon_256x256@2x.png", 512),
            ("icon_512x512.png", 512),
            ("icon_512x512@2x.png", 1024),
        ]
        for fname, px in specs:
            padded.resize((px, px), Image.Resampling.LANCZOS).save(
                os.path.join(iconset, fname), "PNG"
            )
        subprocess.run(
            ["iconutil", "-c", "icns", "-o", os.path.join(assets, "Chaka.icns"), iconset],
            check=True,
        )
    copy_tray(os.path.join(assets, "Tray"))

    # Render crisp Retina 36x36px monochrome black template PNGs for MenuBarExtra
    res_dir = os.path.join(CHAKA_ROOT, "chaka-macos", "Sources", "ChakaMacOS", "Resources")
    os.makedirs(res_dir, exist_ok=True)
    tray_map = {
        "chaka-tray-off.svg": "tray-off@2x.png",
        "chaka-tray-proxy.svg": "tray-proxy@2x.png",
        "chaka-tray-tailnet.svg": "tray-proxy_tailnet@2x.png",
    }
    with tempfile.TemporaryDirectory() as tmp:
        for src_name, dst_name in tray_map.items():
            svg_txt = open(os.path.join(BRAND_DIR, src_name), encoding="utf-8").read()
            svg_black = svg_txt.replace("currentColor", "#000000")
            tmp_svg = os.path.join(tmp, src_name)
            open(tmp_svg, "w", encoding="utf-8").write(svg_black)
            subprocess.run(
                ["rsvg-convert", "-w", "36", "-h", "36", "-o", os.path.join(res_dir, dst_name), tmp_svg],
                check=True,
            )


def export_windows(master_rgb):
    assets = os.path.join(CHAKA_ROOT, "chaka-windows", "assets")
    os.makedirs(assets, exist_ok=True)
    sizes = [16, 24, 32, 48, 64, 128, 256]
    base_rgba = squircle_rgba(master_rgb, 256)
    base_rgba.save(
        os.path.join(assets, "chaka.ico"),
        format="ICO",
        sizes=[(s, s) for s in sizes],
    )
    copy_tray(os.path.join(assets, "tray"))


def export_linux(master_rgb):
    base = os.path.join(CHAKA_ROOT, "chaka-linux", "assets", "icons")
    scalable = os.path.join(base, "hicolor", "scalable", "apps")
    os.makedirs(scalable, exist_ok=True)
    shutil.copy2(APP_SVG, os.path.join(scalable, "xyz.asumi.chaka.svg"))
    for px in (256, 512):
        d = os.path.join(base, "hicolor", f"{px}x{px}", "apps")
        os.makedirs(d, exist_ok=True)
        squircle_rgba(master_rgb, px).save(
            os.path.join(d, "xyz.asumi.chaka.png"), "PNG", optimize=True
        )
    copy_tray(os.path.join(base, "tray"))


def export_android(master_rgb, solid_outer, solid_hole):
    res = os.path.join(CHAKA_ROOT, "chaka-android", "app", "src", "main", "res")
    # Adaptive icon foreground (108dp viewport, safe zone centered 66dp -> ~0.61 scale)
    fg_outer = rounded_polygon_path(chakana_vertices(54.0, 54.0, a=8.6, s=9.6), radius=3.3)
    fg_inner = rounded_square_path(54.0, 54.0, half=10.6, r=3.6)

    write_text(
        os.path.join(res, "drawable", "ic_launcher_background.xml"),
        """<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    xmlns:aapt="http://schemas.android.com/aapt"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <path android:pathData="M0,0h108v108h-108z">
        <aapt:attr name="android:fillColor">
            <gradient
                android:startX="0"
                android:startY="0"
                android:endX="0"
                android:endY="108"
                android:type="linear">
                <item android:offset="0" android:color="#FF1C253B" />
                <item android:offset="1" android:color="#FF070A12" />
            </gradient>
        </aapt:attr>
    </path>
</vector>
""",
    )
    write_text(
        os.path.join(res, "drawable", "ic_launcher_foreground.xml"),
        f"""<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <path
        android:pathData="{fg_outer}"
        android:strokeColor="#FFEAF0FA"
        android:strokeWidth="4.6"
        android:strokeLineJoin="round" />
    <path
        android:pathData="{fg_inner}"
        android:strokeColor="#FFEAF0FA"
        android:strokeWidth="4.2"
        android:strokeLineJoin="round" />
</vector>
""",
    )
    write_text(
        os.path.join(res, "drawable", "ic_qs_chaka.xml"),
        f"""<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="24dp"
    android:height="24dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#FFFFFFFF"
        android:fillType="evenOdd"
        android:pathData="{solid_outer} {solid_hole}" />
</vector>
""",
    )
    mipmap = os.path.join(res, "mipmap-xxxhdpi")
    os.makedirs(mipmap, exist_ok=True)
    squircle_rgba(master_rgb, 192).save(
        os.path.join(mipmap, "ic_launcher.png"), "PNG", optimize=True
    )


def export_ios(master_rgb):
    assets = os.path.join(CHAKA_ROOT, "chaka-ios", "Assets")
    os.makedirs(assets, exist_ok=True)
    # Apple App Store forbids alpha channel on iOS 1024x1024 AppIcon
    master_rgb.convert("RGB").resize((1024, 1024), Image.Resampling.LANCZOS).save(
        os.path.join(assets, "AppIcon-1024.png"), "PNG", optimize=True
    )


def main():
    solid_outer, solid_hole = generate_brand_svgs()
    master_rgb = Image.open(APP_PNG).convert("RGB")
    export_macos(master_rgb)
    export_windows(master_rgb)
    export_linux(master_rgb)
    export_android(master_rgb, solid_outer, solid_hole)
    export_ios(master_rgb)
    print("Exported V2-2d brand assets to all 5 client repositories.")


if __name__ == "__main__":
    main()
