"""Entry point: loads the config, starts the heartbeat and poller loops, and stops them on
SIGINT / SIGTERM (Ctrl+C, `systemctl stop`).

    bbr-printer --config config.toml

Exit codes: 0 after a requested stop, 1 if a loop crashed or startup failed, 2 if the
configuration is invalid. Anything but 0 lets systemd's `Restart=on-failure` start it again.
"""

from __future__ import annotations

import argparse
import logging
import os
import signal
import sys
import threading
from collections.abc import Callable
from pathlib import Path
from types import FrameType

from bbr_printer.api import APIClient
from bbr_printer.config import Config, ConfigError, LoggingConfig
from bbr_printer.devices import Printer
from bbr_printer.heartbeat import Heartbeat
from bbr_printer.poller import Poller

log = logging.getLogger(__name__)

DEFAULT_CONFIG_FILEPATH = Path(__file__).resolve().parents[2] / "config.toml"

EXIT_OK = 0
EXIT_FAILURE = 1
EXIT_CONFIG = 2

# How often the main thread wakes up while waiting, so it stays responsive to signals
# (on Windows, an untimed wait or join can't be interrupted by Ctrl+C).
_WAIT_STEP = 0.5  # seconds


class LoopCrashedError(Exception):
    """A loop's thread ended without being asked to stop. Its error is already logged."""


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    setup_logging(LoggingConfig())

    try:
        config = Config.load(args.config)
    except ConfigError as e:
        log.error("invalid configuration: %s", e)
        return EXIT_CONFIG
    setup_logging(config.logging)

    stop = threading.Event()
    install_signal_handlers(stop)
    try:
        run(config, stop)
    except ValueError as e:  # raised by the constructors, e.g. an unknown printer profile
        log.error("invalid configuration: %s", e)
        return EXIT_CONFIG
    except LoopCrashedError:
        return EXIT_FAILURE
    except Exception:
        log.exception("startup failed")
        return EXIT_FAILURE
    return EXIT_OK


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog="bbr-printer",
        description="Fetch this printer's messages from the BBR API and print them while sending heartbeats.",
    )
    parser.add_argument(
        "-c",
        "--config",
        type=Path,
        default=DEFAULT_CONFIG_FILEPATH,
        help=f"filepath to config.toml (default: {DEFAULT_CONFIG_FILEPATH})",
    )
    return parser.parse_args(argv)


def setup_logging(config: LoggingConfig) -> None:
    """Send the logs to stdout (journald collects them under systemd), at the configured level.

    Under systemd the timestamp is left out, since journald adds its own. Can be called again
    to change the level.

    Args:
        config (LoggingConfig): the [logging] section of config.toml.
    """
    under_journald = "JOURNAL_STREAM" in os.environ
    fmt = "%(levelname)s [%(threadName)s] %(name)s: %(message)s"
    logging.basicConfig(
        level=config.level,
        format=fmt if under_journald else f"%(asctime)s {fmt}",
        stream=sys.stdout,
        force=True,  # replace the handler of an earlier call
    )
    # One line per request at DEBUG would drown everything else.
    logging.getLogger("urllib3").setLevel(max(logging.INFO, logging.getLevelNamesMapping()[config.level]))


def install_signal_handlers(stop: threading.Event) -> None:
    """Set `stop` on SIGINT and SIGTERM, so both loops finish their current step and exit.

    A second signal exits at once, without waiting for a print in progress. Must be called
    from the main thread.

    Args:
        stop (threading.Event): the event both loops watch.
    """

    def handle(signum: int, _frame: FrameType | None) -> None:
        name = signal.Signals(signum).name
        if stop.is_set():
            log.warning("%s again, exiting without waiting", name)
            os._exit(EXIT_FAILURE)
        log.info("%s received, stopping after the current step (send it again to force)", name)
        stop.set()

    signal.signal(signal.SIGINT, handle)
    signal.signal(signal.SIGTERM, handle)


def run(config: Config, stop: threading.Event) -> None:
    """Open the API client and the printer, run both loops in threads, and wait for them.

    Returns once `stop` is set and both loops have finished. If one loop ends on its own
    (it crashed), the other is stopped too.

    Args:
        config (Config): the validated configuration.
        stop (threading.Event): set it to stop both loops.

    Raises:
        ValueError: if the printer's config doesn't fit its profile.
        LoopCrashedError: if a loop ended without being asked to.
    """
    with APIClient(config.api) as api, Printer(config.printer) as printer:
        log.info("starting: API %s, printer %s", config.api.api_url, printer)
        heartbeat = Heartbeat(api, printer, config.loops)
        poller = Poller(api, printer, config)

        crashed: list[str] = []
        threads = [
            _start_loop("heartbeat", heartbeat.run, stop, crashed),
            _start_loop("poller", poller.run, stop, crashed),
        ]

        while not stop.is_set():
            stop.wait(_WAIT_STEP)
        for thread in threads:
            while thread.is_alive():
                thread.join(_WAIT_STEP)

    if crashed:
        raise LoopCrashedError(", ".join(crashed))
    log.info("stopped")


def _start_loop(
    name: str,
    target: Callable[[threading.Event], None],
    stop: threading.Event,
    crashed: list[str],
) -> threading.Thread:
    """Start a loop in its own thread, stopping everything if it ends on its own.

    Args:
        name (str): the loop's name, for the thread and the logs.
        target (Callable[[threading.Event], None]): the loop, e.g. Heartbeat.run.
        stop (threading.Event): passed to the loop; set if the loop ends unexpectedly.
        crashed (list[str]): the loop's name is appended to it if it ends unexpectedly.

    Returns:
        threading.Thread: the started thread.
    """

    def body() -> None:
        try:
            target(stop)
        except Exception:
            log.exception("the %s loop crashed", name)
        if not stop.is_set():
            log.error("the %s loop ended unexpectedly, stopping", name)
            crashed.append(name)
            stop.set()

    thread = threading.Thread(target=body, name=name)
    thread.start()
    return thread


if __name__ == "__main__":
    raise SystemExit(main())
