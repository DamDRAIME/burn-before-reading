"""The heartbeat loop: tells the server, at regular interval, that the printer is alive.

Each beat asks the printer for its status and sends it with `POST /printer/heartbeat`, so the
website shows the printer as online, along with its problem if it has one (paper out, cover
open, unreachable...). The server shows a printer as offline after 2 missed heartbeats.

The loop runs in its own thread until `stop` is set, and never dies on an error: when the API
can't be reached it backs off, doubling the wait up to `max_backoff`, and logs once per problem
rather than on every beat.

    stop = threading.Event()
    heartbeat = Heartbeat(api, printer, config.loops)
    threading.Thread(target=heartbeat.run, args=(stop,), name="heartbeat").start()
"""

from __future__ import annotations

import logging
import threading
import time

from bbr_printer.api import APIClient, APIError, AuthError, TransientError
from bbr_printer.config import LoopsConfig
from bbr_printer.devices import Printer, PrinterParsedStatus

log = logging.getLogger(__name__)


class Heartbeat:
    """The heartbeat loop for a printer, periodically reporting its status to the server."""

    def __init__(self, api: APIClient, printer: Printer, config: LoopsConfig) -> None:
        """Initialize the heartbeat loop.

        Args:
            api (APIClient): the client the heartbeat is sent with.
            printer (Printer): the printer whose status is reported.
            config (LoopsConfig): the [loops] section (heartbeat_interval, initial_backoff, max_backoff).
        """
        self._api = api
        self._printer = printer
        self._config = config
        self._failures = 0  # consecutive failed beats, for the backoff
        self._last_problem: str | None = None  # the last API problem logged, to log each one once

    def run(self, stop: threading.Event) -> None:
        """Beat until `stop` is set. Meant as a thread's target.

        The first beat is sent at once. The interval counts from the start of each beat, so
        a slow status query or request doesn't push the next beat later.

        Args:
            stop (threading.Event): set it to end the loop; the current wait is cut short.
        """
        log.info("heartbeat started (every %gs)", self._config.heartbeat_interval)
        while not stop.is_set():
            started = time.monotonic()
            delay = self.beat()
            stop.wait(max(0.0, delay - (time.monotonic() - started)))
        log.info("heartbeat stopped")

    def beat(self) -> float:
        """Send one heartbeat with the printer's current status.

        Returns:
            float: how long to wait, from the start of this beat, before the next one:
                the heartbeat interval, or longer while the API keeps failing.
        """
        status = self._printer.status()  # never raises: an unreachable printer is a status too
        error = None if status is PrinterParsedStatus.OK else str(status)

        try:
            self._api.heartbeat(error)
        except AuthError as e:
            # Retrying won't fix the token, but exiting would only get us restarted by systemd:
            # keep trying slowly, so the printer comes back by itself once restarted with a good token.
            self._report_failure(str(e), logging.ERROR)
            return self._config.max_backoff
        except TransientError as e:
            self._report_failure(f"heartbeat failed, retrying with backoff: {e}", logging.WARNING)
            return max(self._config.heartbeat_interval, self._backoff())
        except APIError as e:  # 4xx: a bug on one side or the other; retrying is harmless
            self._report_failure(f"heartbeat rejected: {e}", logging.ERROR)
            return max(self._config.heartbeat_interval, self._backoff())
        except Exception:  # noqa: BLE001 - the heartbeat thread must not die
            log.exception("unexpected error in the heartbeat")
            self._failures += 1
            return max(self._config.heartbeat_interval, self._backoff())

        if self._last_problem is not None:
            log.info("heartbeat sent again after %d failure(s)", self._failures)
        self._failures = 0
        self._last_problem = None
        log.debug("heartbeat sent (%s)", status)
        return self._config.heartbeat_interval

    def _report_failure(self, problem: str, level: int) -> None:
        """Count a failed beat, and log the problem if it differs from the last one.

        Args:
            problem (str): the problem to report in the logs.
            level (int): the logging level.
        """
        self._failures += 1
        if problem != self._last_problem:
            log.log(level, "%s", problem)
            self._last_problem = problem

    def _backoff(self) -> float:
        """The wait after the current run of failures.

        Returns:
            float: initial_backoff doubled for each failure after the first, at most max_backoff.
        """
        exponent = max(0, self._failures - 1)
        return min(self._config.max_backoff, self._config.initial_backoff * 2 ** min(exponent, 32))
