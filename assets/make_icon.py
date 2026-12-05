#!/usr/bin/env python3
"""Generate 喵看's window icon: a black-and-white cartoon cat paw.

Bold cartoon-sticker style, matching the sunglasses-cat brand art:
solid black pads on a thick white sticker backing — the whole paw
silhouette is drawn inflated, blurred and thresholded so the five
pads merge into one sticker outline with rounded joins. The white
halo separates the black pads from a dark taskbar; the black pads
carry the shape on a light taskbar. Thick shapes only — no thin
strokes, no colour — so it still reads as a paw at 16px.

Everything is drawn at 2x and downscaled for smooth edges.

Outputs (next to this script):
  paw.png   1024x1024 master, transparent background
  icon.ico  multi-size Windows icon (16/24/32/48/64/128/256)

Usage: python3 make_icon.py   (needs Pillow)
"""

from PIL import Image, ImageDraw, ImageFilter

SS = 2                          # supersample factor
S = 1024 * SS                   # working canvas
BLACK = (17, 17, 17, 255)       # near-black pads  #111111
WHITE = (255, 255, 255, 255)    # sticker backing
HALO = 38 * SS                  # sticker backing thickness (per side)
BLUR = 16 * SS                  # merge blur -> rounded sticker joins

# Paw geometry (1024-scale coordinates; unchanged from the pink era):
# one main pad ellipse box, and four toes (cx, cy, w, h, angle).
MAIN_PAD = (222, 470, 802, 900)
TOES = [(180, 372, 190, 240, -24), (392, 238, 190, 240, -7),
        (632, 238, 190, 240, 7), (844, 372, 190, 240, 24)]


def toe_layer(cx, cy, w, h, angle, fill, grow):
    """One toe pad (ellipse inflated by `grow`) on its own rotated layer."""
    lw, lh = w * 2 + grow * 4, h * 2 + grow * 4
    layer = Image.new("RGBA", (lw, lh), (0, 0, 0, 0))
    d = ImageDraw.Draw(layer)
    ew, eh = w + grow * 2, h + grow * 2
    box = [(lw - ew) // 2, (lh - eh) // 2, (lw + ew) // 2, (lh + eh) // 2]
    d.ellipse(box, fill=fill)
    layer = layer.rotate(angle, resample=Image.BICUBIC, center=(lw // 2, lh // 2))
    return layer, (cx - lw // 2, cy - lh // 2)


def pads_image(fill, grow=0):
    """All five pads on one transparent layer (SS-scaled coordinates)."""
    img = Image.new("RGBA", (S, S), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    x0, y0, x1, y1 = [v * SS for v in MAIN_PAD]
    d.ellipse([x0 - grow, y0 - grow, x1 + grow, y1 + grow], fill=fill)
    for cx, cy, w, h, ang in TOES:
        layer, pos = toe_layer(cx * SS, cy * SS, w * SS, h * SS, ang, fill, grow)
        img.alpha_composite(layer, pos)
    return img


def sticker_backing():
    """White silhouette: pads inflated by HALO, blurred and thresholded
    so neighbouring pads merge into one outline with rounded joins."""
    layer = pads_image(WHITE, grow=HALO)
    alpha = layer.split()[3]
    alpha = alpha.filter(ImageFilter.GaussianBlur(BLUR))
    alpha = alpha.point(lambda a: 255 if a >= 128 else 0)
    backing = Image.new("RGBA", (S, S), WHITE)
    backing.putalpha(alpha)
    return backing


def main():
    img = sticker_backing()
    img.alpha_composite(pads_image(BLACK))

    img = img.resize((1024, 1024), Image.LANCZOS)
    img.save("paw.png")
    img.save("icon.ico", format="ICO",
             sizes=[(16, 16), (24, 24), (32, 32), (48, 48),
                    (64, 64), (128, 128), (256, 256)])
    print("wrote paw.png and icon.ico")


if __name__ == "__main__":
    main()
