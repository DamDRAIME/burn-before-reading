"""The polling loop: claim → process → print → report, one message at a time.

| Step                                   | Call                                      |
|----------------------------------------|-------------------------------------------|
| Claim the oldest pending message       | `POST /printer/messages/oldest/claim`     |
|   (204: queue empty or quiet hours)    |                                           |
| Clean and lay out the text             | `PATCH /printer/messages/{id}/processed`  |
| Print it                               | `PATCH /printer/messages/{id}/printed`    |
| Any error after the claim              | `PATCH /printer/messages/{id}/failed`     |

The loop runs in its own thread until `stop` is set. The Renderer drives Playwright's sync
API, which only works from the thread that started it: create it inside run(), not in main.

    stop = threading.Event()
    poller = Poller(api, printer, config)
    threading.Thread(target=poller.run, args=(stop,), name="poller").start()
"""

from __future__ import annotations

import logging
import threading

from bbr_printer.api import APIClient
from bbr_printer.config import Config
from bbr_printer.devices import Printer
from bbr_printer.models import Message
from bbr_printer.render import Renderer

log = logging.getLogger(__name__)


class Poller:
    """Claims and prints the printer's messages until stopped."""

    def __init__(self, api: APIClient, printer: Printer, config: Config) -> None:
        """Prepare the loop; nothing is claimed until run().

        Args:
            api (APIClient): the client used to claim and report messages.
            printer (Printer): the printer the messages are printed on.
            config (Config): the whole configuration ([loops] for the waits, [render] and
                [printer] paper_width for the Renderer).
        """
        raise NotImplementedError

    def run(self, stop: threading.Event) -> None:
        """Poll until `stop` is set. Meant as a thread's target.

        Creates the Renderer in this thread and closes it on exit.

        Args:
            stop (threading.Event): set it to end the loop after the current message; the
                current wait is cut short.
        """
        raise NotImplementedError

    def poll_once(self, renderer: Renderer) -> float:
        """Claim the oldest pending message and handle it, if there is one.

        Args:
            renderer (Renderer): renders the claimed message.

        Returns:
            float: how long to wait before the next claim: 0 right after a message (there may
                be more), poll_interval when the queue is empty, or a backoff while the API fails.
        """
        raise NotImplementedError

    def handle(self, message: Message, renderer: Renderer) -> None:
        """Process, print and report one claimed message, or report it failed.

        Args:
            message (Message): the claimed message.
            renderer (Renderer): renders the message.
        """
        raise NotImplementedError

    def _report_failure(self, message: Message, error: str) -> None:
        """Tell the server the message failed, so it goes back in the queue.

        Args:
            message (Message): the claimed message.
            error (str): why it failed, fit for the API's `error` field.
        """
        raise NotImplementedError

    def _backoff(self) -> float:
        """The wait after the current run of API failures.

        Returns:
            float: initial_backoff doubled for each failure after the first, at most max_backoff.
        """
        raise NotImplementedError
