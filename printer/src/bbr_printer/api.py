from importlib.metadata import version
from typing import Self
from uuid import UUID

import pydantic
import requests

from bbr_printer.config import TOKEN_ENV_VAR, APIConfig
from bbr_printer.models import Message

USER_AGENT = f"bbr-printer/{version('bbr-printer')}"

# The server keeps at most 250 characters of a failure, and rejects bodies over 16 KB with 400,
# which would leave the message claimed instead of back in the queue.
MAX_ERROR_LENGTH = 250


class APIError(Exception):
    """Any failed call. `status` is None when the server was never reached."""

    def __init__(self, message: str, status: int | None = None) -> None:
        super().__init__(f"HTTP {status}: {message}" if status is not None else message)
        self.message = message
        self.status = status


class TransientError(APIError):
    """Network error, timeout, 429 or 5xx: try again later, with backoff."""


class AuthError(APIError):
    """401: the token was rotated or is wrong. Retrying won't help; log loudly."""

    def __init__(self, message: str) -> None:
        super().__init__(message, status=401)


class NotFoundError(APIError):
    """404: unknown message, or another printer's."""

    def __init__(self, message: str) -> None:
        super().__init__(message, status=404)


class ConflictError(APIError):
    """409: the message is no longer in the status this call expects."""

    def __init__(self, message: str) -> None:
        super().__init__(message, status=409)


class APIClient:
    def __init__(self, config: APIConfig, session: requests.Session | None = None) -> None:
        self.config = config
        self.session = session or requests.Session()

    def heartbeat(self, error: str | None = None) -> None:
        self._request("POST", "/printer/heartbeat", json={"error": error})

    def claim_oldest(self) -> Message | None:
        response = self._request("POST", "/printer/messages/oldest/claim")
        if response.status_code == 204:
            return None
        return self.parse_message(response)

    def mark_processed(self, message_id: UUID) -> Message:
        response = self._request("PATCH", f"/printer/messages/{message_id}/processed")
        return self.parse_message(response)

    def mark_printed(self, message_id: UUID) -> Message:
        response = self._request("PATCH", f"/printer/messages/{message_id}/printed")
        return self.parse_message(response)

    def mark_failed(self, message_id: UUID, error: str) -> Message:
        error = error[:MAX_ERROR_LENGTH]
        response = self._request("PATCH", f"/printer/messages/{message_id}/failed", json={"error": error})
        return self.parse_message(response)

    def close(self) -> None:
        self.session.close()

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    def _request(self, method: str, path: str, json: dict | None = None) -> requests.Response:
        try:
            response = self.session.request(
                method=method,
                url=f"{self.config.api_url}{path}",
                json=json,
                headers={
                    "Authorization": f"Bearer {self.config.token}",
                    "User-Agent": USER_AGENT,
                },
                timeout=self.config.timeout,
            )
        except requests.RequestException as e:
            # No response at all (DNS, refused, timeout...): there is no status to report.
            raise TransientError(f"{method} {path}: {e}") from e

        status = response.status_code
        if status < 400:
            return response

        reason = _error_reason(response)
        if status == 401:
            raise AuthError(
                f"the server rejected the printer token ({reason}). It was rotated, or it's the wrong one: "
                f"put the current token in {self.config.token_file} or {TOKEN_ENV_VAR}, then restart."
            )
        if status == 404:
            raise NotFoundError(f"{method} {path}: {reason}")
        if status == 409:
            raise ConflictError(f"{method} {path}: {reason}")
        if status == 429 or status >= 500:
            raise TransientError(f"{method} {path}: {reason}", status)
        raise APIError(f"{method} {path}: {reason}", status)

    def parse_message(self, response: requests.Response) -> Message:
        """The message in a 200 response. A body that isn't one (a proxy's or captive portal's page,
        or a server whose format changed) raises APIError, so callers only have API errors to catch."""
        try:
            return Message(**response.json())
        except requests.JSONDecodeError as e:
            raise APIError(f"expected a message, got a {_content_type(response)} body", response.status_code) from e
        except (pydantic.ValidationError, TypeError) as e:  # TypeError: valid JSON but not an object
            raise APIError(f"unexpected message format: {e}", response.status_code) from e


def _error_reason(response: requests.Response) -> str:
    """The server's own error ({"error": "message not found"}), or the HTTP reason for anything else
    (e.g. an HTML page from Cloudflare, which would only clutter the logs)."""
    try:
        body = response.json()
    except requests.JSONDecodeError:
        body = None
    if isinstance(body, dict) and isinstance(body.get("error"), str) and body["error"]:
        return body["error"][:MAX_ERROR_LENGTH]
    return response.reason or "no reason given"


def _content_type(response: requests.Response) -> str:
    return response.headers.get("Content-Type", "").split(";")[0] or "non-JSON"
