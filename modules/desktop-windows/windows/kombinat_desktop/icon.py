"""The icon: a hexagonal box whose colour is the state. `python -m kombinat_desktop.icon FILE` writes the program's own."""
from __future__ import annotations

import sys

from PIL import Image, ImageDraw

COLOURS = {"waiting": "#ff3340", "working": "#f1f0ef", "calm": "#a5a5aa", "offline": "#6b6b70", "app": "#ff3340"}


def draw(mood: str, size: int = 64) -> Image.Image:
    big = size * 4  # drawn large and made smaller, so the edges are smooth
    image = Image.new("RGBA", (big, big))
    pen = ImageDraw.Draw(image)

    def at(x: float, y: float) -> tuple[float, float]:
        return x * big, y * big

    top, bottom, middle = at(0.5, 0.05), at(0.5, 0.95), at(0.5, 0.5)
    left, right = (at(0.1, 0.275), at(0.1, 0.725)), (at(0.9, 0.275), at(0.9, 0.725))
    colour, width = COLOURS[mood], big // 11
    outline = [top, right[0], right[1], bottom, left[1], left[0]]
    if mood in ("waiting", "app"):  # full, so the shape says it too, not only the colour
        pen.polygon([left[0], middle, right[0], right[1], bottom, left[1]], fill=colour)
    pen.line([*outline, top, right[0]], fill=colour, width=width, joint="curve")
    if mood in ("working", "calm"):
        pen.line([left[0], middle, right[0]], fill=colour, width=width, joint="curve")
        pen.line([middle, bottom], fill=colour, width=width)
    return image.resize((size, size), Image.Resampling.LANCZOS)


if __name__ == "__main__":
    draw("app", 256).save(sys.argv[1], sizes=[(n, n) for n in (16, 24, 32, 48, 64, 128, 256)])
