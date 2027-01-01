"""Builds MewHub's symmetrical architectural planar cat crest icon set.

Design: "The Architectural Feline Crown & Orbital Hub"
  - Bilaterally symmetrical two-plane geometric cat emblem on a warm milk-porcelain canvas:
    1. Upper Primary Plane (Warm Caramel-Amber #A46438 -> #874E28): Sculpted twin pointed cat ears
       (circular apex fillets r = 0.075 R), gently arched forehead bridge, and G1-tangent rounded
       upper cheeks framing a calm, monotonic G1-smooth inner negative-space sanctuary.
    2. Lower Secondary Folded Plane (Warm Latte-Amber #B6784A -> #9E6238): Symmetrical orbital
       cradle arc separated from the upper crown by twin 90-deg orthogonal channels (gap = 0.160 R)
       with circular corner fillets.
  - Calibrated for AvatarView 1.35x circular crop clearance, onboarding #FFFDF9 card-frame edge
    separation, small-size contrast down to 20px, and Android's strict 66dp/108dp safe zone.
  - Deterministically rendered via 4x supersampling (4096x4096 -> 1024x1024 4x4 BOX integration)
    using only the Python standard library and Pillow (zero external raster inputs).

Outputs in assets/images/ (1024x1024):
  - icon.png       Opaque RGB full-bleed master icon (iOS / in-app)
  - icon_bg.png    Opaque RGB Android adaptive background (warm milk-porcelain #F8F3EB -> #EAE0D2)
  - icon_fg.png    RGBA Android adaptive foreground (strictly inside central 66dp/108dp safe zone)
  - icon_mono.png  RGBA Android 13+ monochrome pure-white (#FFFFFF) silhouette

Then run `dart run flutter_launcher_icons`.

Usage:
  python3 tool/make_icon.py
"""

import argparse
import math
from pathlib import Path
from PIL import Image, ImageChops, ImageDraw, ImageFilter

REPO_ROOT = Path(__file__).resolve().parent.parent
DEFAULT_OUT_DIR = REPO_ROOT / 'assets' / 'images'

N = 1024
SS = 4  # 4x supersampling (4096x4096 -> 1024x1024 exact 16-sample BOX integration)

# Light-toned palette harmonized with MewColors (lib/ui/theme.dart)
# Warmed subtly so all 4 edges separate cleanly inside onboarding.dart's #FFFDF9 card frame:
BG_TL = (248, 243, 235)    # #F8F3EB (Warm Milk-Porcelain, crisp against #FFFDF9 mat)
BG_TR = (245, 237, 226)    # #F5EDE2 (Soft Cream-Silk)
BG_BL = (243, 234, 224)    # #F3EAE0 (Warm Porcelain, MewColors.porcelain #F4EEE5 family)
BG_BR = (234, 224, 210)    # #EAE0D2 (Soft Champagne-Oat, MewColors.oat #EAE1D4 family)
BG_GLOW = (252, 249, 243)  # #FCF9F3 (Subtle central milk radiance inside negative-space portal)

# Primary Planar Mark (Upper Feline Crown & Cheeks): Warm Caramel-Amber (~4.1:1 - 5.7:1 contrast)
PRI_TOP = (164, 100, 56)   # #A46438 (Harmonized with MewColors.caramel #B07D52)
PRI_BOT = (135, 78, 40)    # #874E28

# Secondary Planar Fold (Lower Orbital Hub Cradle): Warm Latte-Amber (>= 3.16:1 contrast)
SEC_TOP = (182, 120, 74)   # #B6784A (Crisp architectural step from PRI_BOT #874E28 across channel)
SEC_BOT = (158, 98, 56)    # #9E6238


def corner_arc(a, b, c, r: float, steps: int = 64):
    """Exact G1-continuous circular fillet arc between segments (a->b) and (b->c)."""
    v1x, v1y = a[0] - b[0], a[1] - b[1]
    v2x, v2y = c[0] - b[0], c[1] - b[1]
    l1, l2 = math.hypot(v1x, v1y), math.hypot(v2x, v2y)
    u1x, u1y = v1x / l1, v1y / l1
    u2x, u2y = v2x / l2, v2y / l2
    half_t = math.acos(max(-1.0, min(1.0, u1x * u2x + u1y * u2y))) / 2.0
    d = min(r / math.tan(half_t), l1 * 0.49, l2 * 0.49)
    reff = d * math.tan(half_t)
    t1 = (b[0] + u1x * d, b[1] + u1y * d)
    t2 = (b[0] + u2x * d, b[1] + u2y * d)
    bx, by = u1x + u2x, u1y + u2y
    bl = math.hypot(bx, by)
    ccx = b[0] + (bx / bl) * (reff / math.sin(half_t))
    ccy = b[1] + (by / bl) * (reff / math.sin(half_t))
    a1 = math.atan2(t1[1] - ccy, t1[0] - ccx)
    a2 = math.atan2(t2[1] - ccy, t2[0] - ccx)
    da = (a2 - a1 + math.pi) % (2 * math.pi) - math.pi
    return [
        (ccx + reff * math.cos(a1 + da * k / steps), ccy + reff * math.sin(a1 + da * k / steps))
        for k in range(steps + 1)
    ]


def cubic_bezier(p0, p1, p2, p3, steps: int = 96):
    pts = []
    for i in range(steps + 1):
        t = i / steps
        mt = 1.0 - t
        pts.append((
            (mt**3) * p0[0] + 3 * (mt**2) * t * p1[0] + 3 * mt * (t**2) * p2[0] + (t**3) * p3[0],
            (mt**3) * p0[1] + 3 * (mt**2) * t * p1[1] + 3 * mt * (t**2) * p2[1] + (t**3) * p3[1],
        ))
    return pts


def outer_cat_crest_poly(cx: float, cy: float, R: float):
    """Constructs the 100% bilaterally symmetrical, G1/G2-smooth outer geometric cat crest."""
    ear_x, ear_y = 0.79, -1.055
    brow_x, brow_y, brow_mid_y = 0.35, -0.545, -0.605
    cheek_x, cheek_y, chin_y = 0.985, 0.10, 0.895

    def pt(x: float, y: float):
        return (cx + x * R, cy + y * R)

    p_cheek_L = pt(-cheek_x, cheek_y)
    p_ear_L = pt(-ear_x, ear_y)
    p_brow_L = pt(-brow_x, brow_y)
    p_brow_M = pt(0.0, brow_mid_y)
    p_brow_R = pt(brow_x, brow_y)
    p_ear_R = pt(ear_x, ear_y)
    p_cheek_R = pt(cheek_x, cheek_y)

    aim_x = ear_x + (cheek_x - ear_x) * 0.88
    aim_y = ear_y + (cheek_y - ear_y) * 0.62

    c_ear_L = corner_arc(pt(-aim_x, aim_y), p_ear_L, p_brow_L, 0.075 * R, 64)
    c_brow_L = corner_arc(p_ear_L, p_brow_L, p_brow_M, 0.125 * R, 44)
    c_brow_M = corner_arc(p_brow_L, p_brow_M, p_brow_R, 0.92 * R, 48)
    c_brow_R = corner_arc(p_brow_M, p_brow_R, p_ear_R, 0.125 * R, 44)
    c_ear_R = corner_arc(p_brow_R, p_ear_R, pt(aim_x, aim_y), 0.075 * R, 64)

    t_end_R = c_ear_R[-1]
    ux_R = pt(aim_x, aim_y)[0] - p_ear_R[0]
    uy_R = pt(aim_x, aim_y)[1] - p_ear_R[1]
    ul_R = math.hypot(ux_R, uy_R)
    ux_R, uy_R = ux_R / ul_R, uy_R / ul_R
    dy_span = max(1e-3, p_cheek_R[1] - t_end_R[1])
    h1 = (dy_span * 0.42) / max(0.2, uy_R)
    ctrl_R1 = (t_end_R[0] + ux_R * h1, t_end_R[1] + uy_R * h1)
    ctrl_R2 = (p_cheek_R[0], p_cheek_R[1] - dy_span * 0.44)
    right_cheek_up = cubic_bezier(t_end_R, ctrl_R1, ctrl_R2, p_cheek_R, 64)

    t_start_L = c_ear_L[0]
    ctrl_L1 = (p_cheek_L[0], p_cheek_L[1] - dy_span * 0.44)
    ctrl_L2 = (2 * cx - ctrl_R1[0], ctrl_R1[1])
    left_cheek_up = cubic_bezier(p_cheek_L, ctrl_L1, ctrl_L2, t_start_L, 64)

    jaw_h_px = (chin_y - cheek_y) * R
    right_jaw = cubic_bezier(
        p_cheek_R,
        (p_cheek_R[0], p_cheek_R[1] + jaw_h_px * 0.56),
        (cx + cheek_x * R * 0.55, cy + chin_y * R),
        pt(0.0, chin_y),
        72,
    )
    left_jaw = cubic_bezier(
        pt(0.0, chin_y),
        (cx - cheek_x * R * 0.55, cy + chin_y * R),
        (p_cheek_L[0], p_cheek_L[1] + jaw_h_px * 0.56),
        p_cheek_L,
        72,
    )

    return c_ear_L + c_brow_L + c_brow_M + c_brow_R + c_ear_R + right_cheek_up + right_jaw + left_jaw + left_cheek_up


def inner_serene_portal_poly(cx: float, cy: float, R: float, wall_frac: float = 0.312):
    """Constructs a 100% G1-smooth, strictly non-oscillating feline inner negative-space sanctuary."""
    ix = 0.985 - wall_frac       # 0.673
    iy_eq = 0.08
    iy_chin = 0.895 - wall_frac  # 0.583

    def pt(x: float, y: float):
        return (cx + x * R, cy + y * R)

    p_L = pt(-ix, iy_eq)
    p_R = pt(+ix, iy_eq)
    jaw_h_px = (iy_chin - iy_eq) * R

    right_jaw = cubic_bezier(
        p_R,
        (p_R[0], p_R[1] + jaw_h_px * 0.56),
        (cx + ix * R * 0.55, cy + iy_chin * R),
        pt(0.0, iy_chin),
        72,
    )
    left_jaw = cubic_bezier(
        pt(0.0, iy_chin),
        (cx - ix * R * 0.55, cy + iy_chin * R),
        (p_L[0], p_L[1] + jaw_h_px * 0.56),
        p_L,
        72,
    )

    pk_L = pt(-0.495, -0.348)
    pk_R = pt(+0.495, -0.348)
    p_mid = pt(0.0, -0.288)

    side_L = cubic_bezier(p_L, pt(-ix, -0.155), pt(-0.625, -0.348), pk_L, 64)
    bridge_L = cubic_bezier(pk_L, pt(-0.34, -0.348), pt(-0.20, -0.288), p_mid, 56)
    bridge_R = cubic_bezier(p_mid, pt(+0.20, -0.288), pt(+0.34, -0.348), pk_R, 56)
    side_R = cubic_bezier(pk_R, pt(+0.625, -0.348), pt(+ix, -0.155), p_R, 64)

    return side_L + bridge_L + bridge_R + side_R + right_jaw + left_jaw


def stroke_line_mask(size: int, p0, p1, w: float) -> Image.Image:
    m = Image.new('L', (size, size), 0)
    d = ImageDraw.Draw(m)
    dx, dy = p1[0] - p0[0], p1[1] - p0[1]
    L = math.hypot(dx, dy)
    nx, ny = -dy / L * (w / 2.0), dx / L * (w / 2.0)
    d.polygon(
        [(p0[0] + nx, p0[1] + ny), (p1[0] + nx, p1[1] + ny), (p1[0] - nx, p1[1] - ny), (p0[0] - nx, p0[1] - ny)],
        fill=255,
    )
    return m


def render_crest_plane_masks(
    canvas_size: int,
    r_frac: float,
    center_xy: tuple[float, float],
) -> tuple[Image.Image, Image.Image, Image.Image]:
    """Renders 4x-supersampled anti-aliased masks: (primary_crown_mask, secondary_cradle_mask, combined_mono_mask)."""
    S = canvas_size * SS
    cx, cy = center_xy[0] * SS, center_xy[1] * SS
    R = canvas_size * r_frac * SS

    outer = Image.new('L', (S, S), 0)
    ImageDraw.Draw(outer).polygon(outer_cat_crest_poly(cx, cy, R), fill=255)

    inner = Image.new('L', (S, S), 0)
    ImageDraw.Draw(inner).polygon(inner_serene_portal_poly(cx, cy, R, wall_frac=0.312), fill=255)
    shell = ImageChops.subtract(outer, inner)

    # Twin 90-deg orthogonal architectural channels (gap = 0.160 R, >= 1.0px even at 20px)
    gap = R * 0.160
    cL = stroke_line_mask(S, (cx - R * 0.45, cy + R * 0.23), (cx - R * 0.94, cy + R * 0.69), gap)
    cR = stroke_line_mask(S, (cx + R * 0.45, cy + R * 0.23), (cx + R * 0.94, cy + R * 0.69), gap)
    cuts = ImageChops.lighter(cL, cR)

    sliced = ImageChops.subtract(shell, cuts)
    r_blur = R * 0.029
    bbox = cuts.getbbox()
    pad = int(r_blur * 4 + 10)
    bx0, by0 = max(0, bbox[0] - pad), max(0, bbox[1] - pad)
    bx1, by1 = min(S, bbox[2] + pad), min(S, bbox[3] + pad)

    sub_s = sliced.crop((bx0, by0, bx1, by1))
    sub_c = cuts.crop((bx0, by0, bx1, by1))
    fil = sub_s.filter(ImageFilter.GaussianBlur(radius=r_blur)).point(lambda v: 255 if v >= 128 else 0)
    zon = sub_c.filter(ImageFilter.GaussianBlur(radius=r_blur * 1.6)).point(lambda v: 255 if v > 3 else 0)

    full_hi = shell.copy()
    sub_b = full_hi.crop((bx0, by0, bx1, by1))
    sub_b.paste(fil, mask=zon)
    full_hi.paste(sub_b, (bx0, by0))

    lower_zone = Image.new('L', (S, S), 0)
    ImageDraw.Draw(lower_zone).polygon(
        [
            (0, int(cy + R * 0.69)),
            (cx - R * 0.94, cy + R * 0.69),
            (cx - R * 0.45, cy + R * 0.23),
            (cx + R * 0.45, cy + R * 0.23),
            (cx + R * 0.94, cy + R * 0.69),
            (S, int(cy + R * 0.69)),
            (S, S),
            (0, S),
        ],
        fill=255,
    )
    sec_hi = ImageChops.darker(full_hi, lower_zone)
    pri_hi = ImageChops.subtract(full_hi, sec_hi)

    pri = pri_hi.resize((canvas_size, canvas_size), Image.Resampling.BOX)
    sec = sec_hi.resize((canvas_size, canvas_size), Image.Resampling.BOX)
    mono = full_hi.resize((canvas_size, canvas_size), Image.Resampling.BOX)
    return pri, sec, mono


def build_milk_porcelain_background(size: int) -> Image.Image:
    """Builds a warm, airy milk-porcelain canvas (#F8F3EB -> #EAE0D2) with #FCF9F3 central radiance."""
    g_sz = 256
    buf = bytearray(g_sz * g_sz * 3)
    inv = 1.0 / (g_sz - 1)
    cx, cy = (g_sz - 1) * 0.50, (g_sz - 1) * 0.49
    r_glow = g_sz * 0.58
    idx = 0
    for y in range(g_sz):
        ty = y * inv
        omt = 1.0 - ty
        lr = BG_TL[0] * omt + BG_BL[0] * ty
        lg = BG_TL[1] * omt + BG_BL[1] * ty
        lb = BG_TL[2] * omt + BG_BL[2] * ty
        rr = BG_TR[0] * omt + BG_BR[0] * ty
        rg = BG_TR[1] * omt + BG_BR[1] * ty
        rb = BG_TR[2] * omt + BG_BR[2] * ty
        dy_n = (y - cy) / r_glow
        dy_sq = dy_n * dy_n
        for x in range(g_sz):
            tx = x * inv
            r = lr * (1.0 - tx) + rr * tx
            g = lg * (1.0 - tx) + rg * tx
            b = lb * (1.0 - tx) + rb * tx
            dx_n = (x - cx) / r_glow
            d_sq = dx_n * dx_n + dy_sq
            if d_sq < 1.0:
                w = 0.22 * ((1.0 - d_sq) ** 2)
                r = r * (1.0 - w) + BG_GLOW[0] * w
                g = g * (1.0 - w) + BG_GLOW[1] * w
                b = b * (1.0 - w) + BG_GLOW[2] * w
            buf[idx] = max(0, min(255, round(r)))
            buf[idx + 1] = max(0, min(255, round(g)))
            buf[idx + 2] = max(0, min(255, round(b)))
            idx += 3
    return Image.frombytes('RGB', (g_sz, g_sz), bytes(buf)).resize((size, size), Image.Resampling.BICUBIC)


def build_two_plane_foreground(pri_mask: Image.Image, sec_mask: Image.Image) -> Image.Image:
    """Maps each plane's tonal gradient across its own vertical span for crisp architectural hierarchy."""
    w, h = pri_mask.size
    p_bb = pri_mask.getbbox() or (0, 0, w, h)
    s_bb = sec_mask.getbbox() or (0, 0, w, h)
    p_span = max(1, p_bb[3] - p_bb[1])
    s_span = max(1, s_bb[3] - s_bb[1])

    pri_buf = bytearray(w * h * 3)
    sec_buf = bytearray(w * h * 3)
    for y in range(h):
        tp = max(0.0, min(1.0, (y - p_bb[1]) / p_span))
        pr = round(PRI_TOP[0] * (1.0 - tp) + PRI_BOT[0] * tp)
        pg = round(PRI_TOP[1] * (1.0 - tp) + PRI_BOT[1] * tp)
        pb = round(PRI_TOP[2] * (1.0 - tp) + PRI_BOT[2] * tp)

        ts = max(0.0, min(1.0, (y - s_bb[1]) / s_span))
        sr = round(SEC_TOP[0] * (1.0 - ts) + SEC_BOT[0] * ts)
        sg = round(SEC_TOP[1] * (1.0 - ts) + SEC_BOT[1] * ts)
        sb = round(SEC_TOP[2] * (1.0 - ts) + SEC_BOT[2] * ts)

        pri_buf[y * w * 3 : (y + 1) * w * 3] = bytes((pr, pg, pb)) * w
        sec_buf[y * w * 3 : (y + 1) * w * 3] = bytes((sr, sg, sb)) * w

    out = Image.new('RGBA', (w, h), (0, 0, 0, 0))
    sec_layer = Image.frombytes('RGB', (w, h), bytes(sec_buf)).convert('RGBA')
    sec_layer.putalpha(sec_mask)
    out.alpha_composite(sec_layer)

    pri_layer = Image.frombytes('RGB', (w, h), bytes(pri_buf)).convert('RGBA')
    pri_layer.putalpha(pri_mask)
    out.alpha_composite(pri_layer)
    return out


def measure_mask_metrics(mask: Image.Image) -> dict:
    """Measures exact bounding box, centroid, open-light ratio, and strict max radius (alpha > 0)."""
    w, h = mask.size
    cx, cy = (w - 1) / 2.0, (h - 1) / 2.0
    data = mask.tobytes()
    min_x, min_y, max_x, max_y = w, h, 0, 0
    best_r_sq = 0.0
    sum_x, sum_y, sum_w = 0.0, 0.0, 0.0
    for y in range(h):
        dy = y - cy
        dy_sq = dy * dy
        row = y * w
        for x in range(w):
            a = data[row + x]
            if a > 0:
                r_sq = (x - cx) ** 2 + dy_sq
                if r_sq > best_r_sq:
                    best_r_sq = r_sq
                sum_x += x * a
                sum_y += y * a
                sum_w += a
            if a > 12:
                if x < min_x:
                    min_x = x
                if x > max_x:
                    max_x = x
                if y < min_y:
                    min_y = y
                if y > max_y:
                    max_y = y
    open_light_pct = (1.0 - (sum_w / (255.0 * w * h))) * 100.0
    return {
        'bbox': (min_x, min_y, max_x + 1, max_y + 1),
        'max_radius': math.sqrt(best_r_sq),
        'centroid': (sum_x / sum_w, sum_y / sum_w),
        'open_light_pct': open_light_pct,
    }


def generate_icons(out_dir: Path) -> None:
    out_dir.mkdir(parents=True, exist_ok=True)

    # 1. Build 1024x1024 warm milk-porcelain adaptive background (#F8F3EB -> #EAE0D2)
    bg = build_milk_porcelain_background(N)
    bg.save(out_dir / 'icon_bg.png', optimize=True)

    # 2. Build 1024x1024 iOS / master full-bleed emblem (r_frac=0.285 => ~56.3% span, <= 379.26px AvatarView 1.35x clip)
    ios_pri, ios_sec, ios_mono = render_crest_plane_masks(N, r_frac=0.285, center_xy=(N * 0.500, N * 0.514))
    ios_metrics = measure_mask_metrics(ios_mono)
    if ios_metrics['max_radius'] > (N / 2.0) / 1.35 - 16.0:
        raise RuntimeError(f"AvatarView 1.35x clearance too tight: {ios_metrics['max_radius']:.1f}px")
    ios_fg = build_two_plane_foreground(ios_pri, ios_sec)

    full_icon = bg.convert('RGBA')
    full_icon.alpha_composite(ios_fg)
    full_icon_rgb = full_icon.convert('RGB')
    full_icon_rgb.save(out_dir / 'icon.png', optimize=True)

    # 3. Build 1024x1024 Android Adaptive Foreground (icon_fg.png) & Monochrome (icon_mono.png)
    # r_frac = 0.200 keeps strict max_radius ~247.3px (<= 260px <= 312.89px 66dp/108dp safe circle)
    fg_pri, fg_sec, fg_mono = render_crest_plane_masks(N, r_frac=0.200, center_xy=(N * 0.500, N * 0.510))
    fg_metrics = measure_mask_metrics(fg_mono)
    if fg_metrics['max_radius'] > 260.0:
        raise RuntimeError(f"Safe zone budget exceeded: {fg_metrics['max_radius']:.1f}px > 260px")

    fg_layer = build_two_plane_foreground(fg_pri, fg_sec)
    fg_layer.save(out_dir / 'icon_fg.png', optimize=True)

    # 4. Android 13+ Monochrome Themed Icon (pure #FFFFFF RGB + alpha silhouette)
    mono = Image.new('RGBA', (N, N), (255, 255, 255, 0))
    mono.putalpha(fg_mono)
    mono.save(out_dir / 'icon_mono.png', optimize=True)

    ib = ios_metrics['bbox']
    fb = fg_metrics['bbox']
    print(
        f"Generated MewHub master icons in {out_dir}:\n"
        f"  icon.png      bbox={ib} ({ib[2]-ib[0]}x{ib[3]-ib[1]}px, {(ib[2]-ib[0])/N*100:.1f}% span) "
        f"margins=(L:{ib[0]}, T:{ib[1]}, R:{N-ib[2]}, B:{N-ib[3]}) "
        f"max_r={ios_metrics['max_radius']:.2f}px (<= 379.26px AvatarView 1.35x) "
        f"open_light={ios_metrics['open_light_pct']:.1f}%\n"
        f"  icon_fg.png   bbox={fb} ({fb[2]-fb[0]}x{fb[3]-fb[1]}px) strict_max_r={fg_metrics['max_radius']:.2f}px "
        f"({fg_metrics['max_radius']/N*200:.2f}% dia <= 61.11% safe zone)"
    )


def main() -> None:
    parser = argparse.ArgumentParser(description="Deterministically generate MewHub's 1024x1024 master icon assets.")
    parser.add_argument(
        '--out-dir',
        type=Path,
        default=DEFAULT_OUT_DIR,
        help=f'Output directory for icon.png, icon_bg.png, icon_fg.png, and icon_mono.png (default: {DEFAULT_OUT_DIR})',
    )
    args = parser.parse_args()
    generate_icons(args.out_dir)


if __name__ == '__main__':
    main()
