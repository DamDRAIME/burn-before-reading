"""The thermal printer, over USB, the network or a serial port.

python-escpos already gives the three connections one interface (`Usb`, `Network`, `Serial`
are all `Escpos`), so this module only picks the class from the config and adds what the
loops need on top of it:

  - one lock: the heartbeat thread queries the status while the poller thread prints, and
    their bytes must not interleave on the wire;
  - reconnection: after any I/O error the connection is dropped and reopened on next use,
    so unplugging the printer or rebooting it doesn't need a restart;
  - one exception, PrinterError, whose message is short enough for the API's `error` fields;
  - the printer's real-time status (DLE EOT) as a PrinterProblem for the heartbeat.

    printer = Printer(config.printer)
    printer.print_image(renderer.render(message))   # raises PrinterError
    api.heartbeat(printer.status())                  # a PrinterProblem (a str), or None when it's fine
    log.info("printing on %s", printer)              # USB 0fe6:811e
"""

from __future__ import annotations

import logging
import threading
from collections.abc import Callable, Generator
from contextlib import contextmanager
from dataclasses import dataclass
from enum import StrEnum
from typing import Self, TypeVar

from escpos.capabilities import BaseProfile, get_profile
from escpos.constants import RT_STATUS_ONLINE, RT_STATUS_PAPER
from escpos.escpos import Escpos
from escpos.exceptions import Error as EscposError
from escpos.printer import Network, Serial, Usb
from PIL import Image

from bbr_printer.config import NetworkConfig, PrinterConfig, SerialConfig, USBConfig

try:
    from usb.core import USBTimeoutError
except ImportError:  # pyusb missing: escpos then refuses USB printers with its own error
    USBTimeoutError = None

log = logging.getLogger(__name__)

T = TypeVar("T")

# Limit of each write and status read. Long enough for the printer to take in a whole receipt
# (it accepts data only as fast as it prints), short enough that a hung printer is noticed.
IO_TIMEOUT = 10  # seconds

# How long to wait for the answer to a status query. Printers answer within milliseconds;
# many don't answer at all, and the heartbeat shouldn't wait long for them.
STATUS_TIMEOUT = 1  # seconds

# DLE EOT 2: why the printer is offline.
RT_STATUS_OFFLINE_CAUSE = b"\x10\x04\x02"

# Every DLE EOT answer has bits 1 and 4 set and bits 0 and 7 clear. Anything else is not an
# answer (a printer that ignores status queries, or leftover bytes) and is ignored.
_FIXED_MASK, _FIXED_BITS = 0b1001_0011, 0b0001_0010

# Errors from the connections: pyusb's USBError and pyserial's SerialException are OSErrors,
# python-escpos raises its own on open, and asserts the device is open before each write.
_IO_ERRORS = (OSError, EscposError, AssertionError)

# A status query nobody answered: sockets raise TimeoutError, pyusb USBTimeoutError.
_TIMEOUT_ERRORS: tuple[type[Exception], ...] = (TimeoutError,)
if USBTimeoutError is not None:
    _TIMEOUT_ERRORS += (USBTimeoutError,)


class PrinterError(Exception):
    """The printer can't be reached or can't print. The message is fit for the API's `error` fields."""


class PrinterParsedStatus(StrEnum):
    OK = "ok"  # OK or Unknown status
    UNREACHABLE = "printer unreachable"
    COVER_OPEN = "cover open"
    PAPER_OUT = "paper out"
    ERROR = "printer error (cutter jam or overheating)"
    OFFLINE = "printer offline"
    PAPER_LOW = "paper low"


class Printer:
    """One thermal printer, safe to share between the heartbeat and poller threads."""

    def __init__(self, config: PrinterConfig) -> None:
        """Check the config; the printer itself is only connected on first use.

        Args:
            config (PrinterConfig): the [printer] section of config.toml.

        Raises:
            ValueError: if the profile is unknown, or narrower than the paper.
        """
        self._config = config
        self._lock = threading.Lock()
        self._escpos: Escpos | None = None
        self._unreachable: str | None = None  # the last reason status() logged
        self.validate_config(config)  # fail at startup, not at the first message

    def print_image(self, image: Image.Image) -> None:
        """Print one receipt, then feed and cut as configured.

        Args:
            image (Image.Image): image to be printed, at most as wide as the paper.

        Raises:
            PrinterError: if the printer cannot be reached or cannot print the image.
        """

        def job(p: Escpos) -> None:
            p.image(image)
            if self._config.feed_lines:
                p.ln(self._config.feed_lines)
            if self._config.cut:
                p.cut(feed=False)  # already fed above

        self._run(job)

    def status(self) -> PrinterParsedStatus:
        """Ask for the printer's status, as part of the heartbeat.

        Printers that don't answer status queries (many cheap ones, or a wrong in_endpoint)
        are reported as fine: only a failed connection says otherwise. Why the printer is
        unreachable is logged, once each time the reason changes, not on every heartbeat.

        Returns:
            PrinterParsedStatus: the printer status.
        """
        try:
            status = self._run(PrinterStatus.query).describe()
        except PrinterError as e:
            if str(e) != self._unreachable:
                log.warning("%s", e)
                self._unreachable = str(e)
            return PrinterParsedStatus.UNREACHABLE
        if self._unreachable is not None:
            log.info("printer reachable again (%s)", self)
            self._unreachable = None
        return status

    def close(self) -> None:
        """Close the connection, after any print in progress. The next call reconnects."""
        with self._lock:
            self._disconnect()

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    def _run(self, job: Callable[[Escpos], T]) -> T:
        """Run a job on an open connection, holding the lock.

        On any I/O error the connection is dropped, so the next call reconnects.

        Args:
            job (Callable[[Escpos], T]): job to be executed on the printer connection.

        Returns:
            T: what the job returned.

        Raises:
            PrinterError: if the printer cannot be reached, or the job failed on an I/O error.
        """
        with self._lock:
            try:
                if self._escpos is None:
                    self._escpos = self._connect()
                return job(self._escpos)
            except _IO_ERRORS as e:
                self._disconnect()
                raise PrinterError(f"printer unreachable ({self}): {_reason(e)}") from e

    def _connect(self) -> Escpos:
        """Open the configured connection (USB, network or serial).

        Returns:
            Escpos: the open printer.

        Raises:
            DeviceNotFoundError: if the printer cannot be found or opened.
        """
        device = self._config.device
        profile = self._config.profile  # a name: escpos doesn't accept the instances it generates
        match device:
            case USBConfig():
                p: Escpos = Usb(
                    idVendor=device.vendor_id,
                    idProduct=device.product_id,
                    in_ep=device.in_endpoint,
                    out_ep=device.out_endpoint,
                    timeout=IO_TIMEOUT * 1000,  # pyusb counts in ms; escpos' default 0 waits forever
                    profile=profile,
                )
            case NetworkConfig():
                p = Network(host=device.host, port=device.port, timeout=IO_TIMEOUT, profile=profile)
            case SerialConfig():
                p = Serial(devfile=device.device, baudrate=device.baudrate, timeout=IO_TIMEOUT, profile=profile)
        _set_paper_width(p.profile, self._config.paper_width)
        p.open()  # raises DeviceNotFoundError; escpos would otherwise open lazily and keep a dead None
        log.info("printer connected (%s)", self)
        return p

    def _disconnect(self) -> None:
        """Close the connection if there is one, ignoring errors: it may already be broken."""
        if self._escpos is None:
            return
        try:
            self._escpos.close()
        except Exception:  # noqa: BLE001 - already broken, nothing more to do
            log.debug("closing the printer failed", exc_info=True)
        self._escpos = None

    def __str__(self) -> str:
        """Where the printer is, for logs and error messages.

        Returns:
            str: "USB 0fe6:811e", "192.168.1.50:9100" or "/dev/ttyUSB0".
        """
        device = self._config.device
        match device:
            case USBConfig():
                return f"USB {device.vendor_id:04x}:{device.product_id:04x}"
            case NetworkConfig():
                return f"{device.host}:{device.port}"
            case SerialConfig():
                return device.device

    @staticmethod
    def validate_config(config: PrinterConfig) -> None:
        """Check the printer profile against the config, without connecting.

        Args:
            config (PrinterConfig): the [printer] section of config.toml.

        Raises:
            ValueError: if the profile is unknown, or its known width is narrower than paper_width.
        """
        try:
            profile = get_profile(config.profile)
        except KeyError:
            raise ValueError(
                f"unknown printer profile {config.profile!r} (list them with `python -m escpos.cli showcapabilities`)"
            ) from None
        max_width = profile.profile_data["media"]["width"]["pixels"]
        if isinstance(max_width, int) and config.paper_width > max_width:
            raise ValueError(
                f"paper_width {config.paper_width} is wider than profile {config.profile!r} allows ({max_width} dots)"
            )


@dataclass(frozen=True)
class PrinterStatus:
    """The printer's answers to the real-time status queries.

    Attributes:
        online (int | None): DLE EOT 1, printer status; None if the printer didn't answer.
        cause (int | None): DLE EOT 2, why it's offline; None if the printer didn't answer.
        paper (int | None): DLE EOT 4, paper sensor; None if the printer didn't answer.
    """

    online: int | None = None
    cause: int | None = None
    paper: int | None = None

    @classmethod
    def query(cls, p: Escpos) -> PrinterStatus:
        """Ask the printer for its status.

        If it doesn't answer the first query, it won't answer the others: don't wait for them,
        so a silent printer costs one STATUS_TIMEOUT per heartbeat, not three.

        Args:
            p (Escpos): an open printer.

        Returns:
            PrinterStatus: the answers; all None if the printer didn't answer.

        Raises:
            OSError: if the connection fails (a missing answer is not an error).
        """
        with _read_timeout(p, STATUS_TIMEOUT):
            online = _query(p, RT_STATUS_ONLINE)
            if online is None:
                return cls()
            return cls(online, _query(p, RT_STATUS_OFFLINE_CAUSE), _query(p, RT_STATUS_PAPER))

    def describe(self) -> PrinterParsedStatus:
        """Turn the status bytes into the heartbeat's error.

        Returns:
            PrinterParsedStatus: printer's status described. PrinterParsedStatus.OK means everything is fine or unknown.
        """
        if self._has(self.cause, 0b0000_0100):
            return PrinterParsedStatus.COVER_OPEN
        if self._has(self.paper, 0b0110_0000) or self._has(self.cause, 0b0010_0000):
            return PrinterParsedStatus.PAPER_OUT
        if self._has(self.cause, 0b0100_0000):
            return PrinterParsedStatus.ERROR
        if self._has(self.online, 0b0000_1000):
            return PrinterParsedStatus.OFFLINE
        if self._has(self.paper, 0b0000_1100):
            return PrinterParsedStatus.PAPER_LOW
        return PrinterParsedStatus.OK

    @staticmethod
    def _has(byte: int | None, bits: int) -> bool:
        """Whether any of the bits is set.

        Args:
            byte (int | None): a status byte, or None if the printer didn't answer.
            bits (int): the mask to test.

        Returns:
            bool: True if the byte is known and has one of the bits set.
        """
        return byte is not None and bool(byte & bits)


def _query(p: Escpos, command: bytes) -> int | None:
    """Send one status query and read the answer.

    Args:
        p (Escpos): an open printer.
        command (bytes): the query, e.g. RT_STATUS_ONLINE (DLE EOT 1).

    Returns:
        int | None: the status byte, or None if the printer didn't answer (or answered garbage).

    Raises:
        OSError: if the connection fails.
    """
    try:
        answer = p.query_status(command)
    except _TIMEOUT_ERRORS:  # the command went through, only the answer is missing
        return None
    if not answer:  # serial returns nothing on timeout
        return None
    byte = answer[-1]  # the latest, if earlier answers were still buffered
    return byte if byte & _FIXED_MASK == _FIXED_BITS else None


@contextmanager
def _read_timeout(p: Escpos, seconds: float) -> Generator[None]:
    """Shorten the read timeout of a socket or serial port while in the `with` block.

    On those connections the read timeout is the same as the one used for printing (IO_TIMEOUT),
    too long to wait for a status answer. USB reads already stop after 1 s. The previous timeout
    is restored on exit, even if the block raises.

    Args:
        p (Escpos): an open printer.
        seconds (float): the read timeout inside the block.

    Yields:
        None
    """
    device = p.device
    if isinstance(p, Network):
        previous = device.gettimeout()
        device.settimeout(seconds)
        try:
            yield
        finally:
            device.settimeout(previous)
    elif isinstance(p, Serial):
        previous = device.timeout
        device.timeout = seconds
        try:
            yield
        finally:
            device.timeout = previous
    else:
        yield


def _set_paper_width(profile: BaseProfile, width: int) -> None:
    """Give the profile the paper's width if it doesn't know it ("default" doesn't).

    Otherwise escpos prints a warning on every image. Only this instance is changed, since
    profile_data is a class attribute shared by every instance of the profile.

    Args:
        profile (BaseProfile): the printer's profile, changed in place.
        width (int): the paper's printable width in dots.
    """
    data = profile.profile_data
    media = data["media"]
    if media["width"]["pixels"] == "Unknown":
        profile.profile_data = {**data, "media": {**media, "width": {**media["width"], "pixels": width}}}


def _reason(error: BaseException) -> str:
    """Describe an error on one line, for PrinterError.

    escpos puts the underlying cause on a second line, and its str() wraps the message
    ("Device not found (...)"): its `msg` is the message itself.

    Args:
        error (BaseException): the error raised by the connection.

    Returns:
        str: the message on one line, or the error's type if it has none.
    """
    text = error.msg if isinstance(error, EscposError) else str(error)
    return " ".join(text.split()) or type(error).__name__
