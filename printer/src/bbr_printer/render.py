"""Turn a claimed message into a 1-bit image the thermal printer can print.

    message (JSON from POST /printer/messages/oldest/claim)
      -> HTML, from a Jinja2 template in printer/templates/
      -> screenshot by headless Chromium (Playwright): laid out at 576 px, drawn at the paper's width in dots
      -> 1-bit image, with ordered dithering so greys and gradients print as dots

The result goes straight to python-escpos:

    with Renderer(config.render, width=config.printer.paper_width) as renderer:
        printer.image(renderer.render(message))

Playwright's sync API is not thread-safe: create the Renderer in the thread that uses it.
Starting Chromium takes a moment on a Pi, so create it once and reuse it for every message.
"""

from __future__ import annotations

import argparse
import io
import logging
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any, Self
from zoneinfo import ZoneInfo

import numpy as np
from jinja2 import Environment, FileSystemLoader, StrictUndefined, select_autoescape
from PIL import Image
from playwright.sync_api import Browser, Playwright, Route, sync_playwright
from playwright.sync_api import Error as PlaywrightError

from bbr_printer.config import RenderConfig
from bbr_printer.models import Message

log = logging.getLogger(__name__)

# printer/src/bbr_printer/render.py -> printer/templates/
DEFAULT_TEMPLATES_DIR = Path(__file__).resolve().parents[2] / "templates"

# Every template is laid out at this width in CSS pixels (80 mm paper, 576 dots). For another
# paper the screenshot is scaled: 384 dots (58 mm) gives x 2/3, the same ratio as the printers'
# own fonts (32 characters per line instead of 48), so the receipt simply prints smaller.
LAYOUT_WIDTH = 576

# Printable width in dots: 576 for 80 mm paper, 384 for 58 mm.
DEFAULT_WIDTH = 576

# Thresholds (0-255) when not dithering: pixels darker than this print black.
MID_THRESHOLD = 128
# On scaled-down paper, thin strokes and rules (a 2 px line becomes 1.33 dots) turn grey:
# a higher threshold keeps them solid.
NARROW_THRESHOLD = 170

# Same look as the website's dithering: a 4x4 Bayer matrix, each cell 2x2 dots.
_BAYER_4 = np.array([[0, 8, 2, 10], [12, 4, 14, 6], [3, 11, 1, 9], [15, 7, 13, 5]], dtype=np.float32)
_THRESHOLDS = (np.kron(_BAYER_4, np.ones((2, 2), dtype=np.float32)) + 0.5) / 16 * 255


class Renderer:
    """Renders messages with the templates of one directory. Use it as a context manager, or call close().

    Templates are looked up first in a folder named after the paper width, then in the
    templates directory itself. A design that needs its own layout on narrow paper gets a
    copy in e.g. `templates/384/poster.html`; every other template is shared and scaled.
    """

    def __init__(
        self,
        config: RenderConfig,
        width: int = DEFAULT_WIDTH,
        templates_dir: Path | str = DEFAULT_TEMPLATES_DIR,
    ) -> None:
        """Check the templates and start Chromium.

        Args:
            config (RenderConfig): the [render] section (template, dithering, time zone, date format, Chromium).
            width (int): the paper's printable width in dots, from [printer] paper_width.
            templates_dir (Path | str): where the templates are; only worth changing for tests.

        Raises:
            ValueError: if the width isn't positive, or the configured template doesn't exist.
            FileNotFoundError: if the templates directory doesn't exist.
            RuntimeError: if Playwright's Chromium is missing and can't be downloaded.
        """
        if width <= 0:
            raise ValueError(f"paper width must be above 0 dots, got {width}")
        self._dir = Path(templates_dir).resolve()
        if not self._dir.is_dir():
            raise FileNotFoundError(f"templates directory not found: {self._dir}")

        self._config = config
        self._width = width
        self._tz = ZoneInfo(config.timezone)
        # Per-width overrides first; the folder may not exist, Jinja then skips it.
        self._search_path = [self._dir / str(width), self._dir]
        self._check_template(config.template)  # fail at startup, not at the first message

        # Autoescape is essential: the content is written by users and goes into HTML.
        # StrictUndefined turns a typo in a template's variable into an error instead of a blank.
        self._env = Environment(
            loader=FileSystemLoader(self._search_path),
            autoescape=select_autoescape(["html"]),
            undefined=StrictUndefined,
        )

        # Rendered pages are written here, so the browser opens them from file:// like the fonts.
        self._tmp = tempfile.TemporaryDirectory(prefix="bbr-render-")
        self._page_path = Path(self._tmp.name) / "receipt.html"

        self._playwright = sync_playwright().start()
        try:
            self._browser = _launch_chromium(self._playwright, config.chromium_path)
            self._context = self._browser.new_context(
                viewport={"width": LAYOUT_WIDTH, "height": 100},  # the screenshot takes the full page height
                # Screenshot pixels per CSS pixel: 1 at 576 dots, 2/3 at 384. Chromium lays the page
                # out once and draws it at the paper's resolution, so text stays sharp.
                device_scale_factor=width / LAYOUT_WIDTH,
                java_script_enabled=False,  # templates don't need it
            )
            # Only local files (the page, base.css, fonts): nothing from a message can reach the network.
            self._context.route("**/*", _allow_local_files_only)
        except Exception:
            self.close()
            raise

    def templates(self) -> list[str]:
        """List the templates available at this paper width, shared or specific to it.

        Returns:
            list[str]: the template names (file names without `.html`), sorted.
        """
        return sorted({p.stem for folder in self._search_path for p in folder.glob("*.html")})

    def _validate_template(self, template: str) -> None:
        """Check that a template exists at this paper width.

        Args:
            template (str): the template name, without `.html`.

        Raises:
            ValueError: if there is no such template.
        """
        if template not in self.templates():
            raise ValueError(f"unknown template {template!r}, expected one of: {', '.join(self.templates())}")

    def render_html(self, message: Message, template: str | None = None) -> str:
        """Fill the template with the message, before it goes to the browser. Handy for debugging.

        Args:
            message (Message): the claimed message.
            template (str | None): overrides the configured template (e.g. to preview another).

        Returns:
            str: the HTML page.

        Raises:
            ValueError: if there is no such template.
        """
        template = template or self._config.template
        self._validate_template(template)
        context = template_context(message, self._tz, self._config.date_format)
        return self._env.get_template(f"{template}.html").render(
            base=self._dir.as_uri() + "/",
            paper_width=self._width,
            **context,
        )

    def render(self, message: Message, template: str | None = None) -> Image.Image:
        """Render the message as the image to print.

        The image is always pure black and white, so python-escpos prints it as is (given
        anything grey, it would apply its own Floyd-Steinberg dithering):
          - 576 dots, dithering on:  ordered dithering, greys and gradients become dots;
          - 576 dots, dithering off: threshold at mid-grey;
          - narrower paper:          generous threshold, whatever the dithering setting.
            Scaling turns thin strokes and rules into grey pixels: dithered, they print as
            broken dots; with the threshold they stay solid. Gradients print solid black.

        Args:
            message (Message): the claimed message.
            template (str | None): overrides the configured template (e.g. to preview another).

        Returns:
            Image.Image: a 1-bit (mode "1") image, as wide as the paper and as tall as it needs.

        Raises:
            ValueError: if there is no such template.
            playwright.sync_api.Error: if Chromium fails to load or screenshot the page.
        """
        self._page_path.write_text(self.render_html(message, template), encoding="utf-8")
        page = self._context.new_page()
        try:
            # networkidle: wait until the fonts and base.css have loaded, not just the HTML.
            page.goto(self._page_path.as_uri(), wait_until="networkidle")
            png = page.screenshot(full_page=True, type="png")
        finally:
            page.close()
        img = Image.open(io.BytesIO(png))
        if img.width != self._width:
            # Widths that don't scale to a whole number of dots (e.g. 500) can be one dot off.
            height = max(1, round(img.height * self._width / img.width))
            img = img.resize((self._width, height), Image.Resampling.LANCZOS)
        if self._width < LAYOUT_WIDTH:
            return threshold(img, NARROW_THRESHOLD)
        if self._config.dithering:
            return dither(img)
        return threshold(img, MID_THRESHOLD)

    def close(self) -> None:
        """Stop Chromium and delete the temporary files. Safe to call more than once."""
        for close in (
            lambda: self._browser.close(),
            lambda: self._playwright.stop(),
            lambda: self._tmp.cleanup(),
        ):
            try:
                close()
            except Exception:  # noqa: BLE001, S110
                pass

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()


def template_context(message: Message, tz: ZoneInfo, date_format: str) -> dict[str, Any]:
    """Build the variables every template receives, from the claim response.

    Args:
        message (Message): the claimed message.
        tz (ZoneInfo): the time zone the date is printed in.
        date_format (str): strftime format of the date.

    Returns:
        dict[str, Any]: content, sender, location, count, date and message_id.
    """
    return {
        "content": message.content,
        "sender": message.sender_name,
        # Not in the claim response yet: printed blank until the server sends it.
        "location": message.sender_location or "",
        "count": str(message.sequence_number).zfill(4),
        "date": message.created_at.astimezone(tz).strftime(date_format).upper(),
        # Only the first block of the UUID is printed: "3f9a2c1e-…" -> "3f9a2c1e".
        "message_id": str(message.id).split("-")[0],
    }


def threshold(image: Image.Image, level: int) -> Image.Image:
    """Convert an image to 1-bit without dithering.

    Args:
        image (Image.Image): the image, in any mode.
        level (int): 0-255; pixels darker than this become black, the others white.

    Returns:
        Image.Image: a 1-bit (mode "1") image.
    """
    gray = image.convert("L")
    return gray.point(lambda v: 255 if v >= level else 0).convert("1", dither=Image.Dither.NONE)


def dither(image: Image.Image) -> Image.Image:
    """Convert an image to 1-bit with ordered dithering, like the website.

    Black and white stay as they are; greys become dots (a 4x4 Bayer matrix, each cell 2x2 dots).

    Args:
        image (Image.Image): the image, in any mode.

    Returns:
        Image.Image: a 1-bit (mode "1") image.
    """
    gray = np.asarray(image.convert("L"), dtype=np.float32)
    height, width = gray.shape
    tile = _THRESHOLDS.shape[0]
    thresholds = np.tile(_THRESHOLDS, (height // tile + 1, width // tile + 1))[:height, :width]
    return Image.fromarray(np.where(gray > thresholds, 255, 0).astype(np.uint8)).convert("1", dither=Image.Dither.NONE)


def _launch_chromium(playwright: Playwright, chromium_path: str | None) -> Browser:
    """Launch Chromium, downloading Playwright's own copy the first time it's missing.

    `pip install` can't download it (packages can't run commands after they're installed),
    so a fresh install would otherwise stop here with "Executable doesn't exist".
    A Chromium given in the config is never replaced: if it's missing, that's an error.

    Args:
        playwright (Playwright): the started Playwright instance.
        chromium_path (str | None): Chromium to use, or None for Playwright's own.

    Returns:
        Browser: the running headless Chromium.

    Raises:
        playwright.sync_api.Error: if the configured Chromium can't be launched.
        RuntimeError: if Playwright's Chromium is missing and can't be downloaded.
    """
    try:
        return playwright.chromium.launch(executable_path=chromium_path)
    except PlaywrightError as e:
        if chromium_path is not None or "Executable doesn't exist" not in str(e):
            raise

    # Only the headless shell, which is all the renderer uses (~100 MB instead of ~300 MB).
    command = [sys.executable, "-m", "playwright", "install", "--only-shell", "chromium"]
    log.warning("Playwright's Chromium is not installed, downloading it once: %s", " ".join(command[1:]))
    try:
        subprocess.run(command, check=True)
    except (OSError, subprocess.CalledProcessError) as e:
        raise RuntimeError(
            "Couldn't download Chromium for Playwright. Run `python -m playwright install --only-shell chromium` "
            "yourself, or set [render] chromium_path to a Chromium already installed (e.g. /usr/bin/chromium)."
        ) from e
    return playwright.chromium.launch()


def _allow_local_files_only(route: Route) -> None:
    """Let the page load local files only, so nothing in a message can reach the network.

    Args:
        route (Route): the request Chromium is about to make.
    """
    if route.request.url.startswith("file://"):
        route.continue_()
    else:
        route.abort()
