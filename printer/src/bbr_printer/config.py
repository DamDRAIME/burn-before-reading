"""Load and validate `config.toml` (see config.example.toml for every option)."""

from __future__ import annotations

import logging
import os
import stat
import tomllib
from pathlib import Path
from typing import Literal, Self
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from pydantic import (
    BaseModel,
    ConfigDict,
    Field,
    PrivateAttr,
    SecretStr,
    ValidationError,
    field_validator,
    model_validator,
)

log = logging.getLogger(__name__)

TOKEN_ENV_VAR = "BBR_PRINTER_TOKEN"
TOKEN_PREFIX = "bbr_printer_"

# The server shows a printer as offline after 2 missed heartbeats (`OnlineTimeout` = 20 s).
SERVER_ONLINE_TIMEOUT = 20


class ConfigError(Exception):
    """The configuration is missing, unreadable or invalid."""


class _Section(BaseModel):
    # extra="forbid": a misspelled key is an error, not a silently ignored option.
    model_config = ConfigDict(extra="forbid", frozen=True)


class APIConfig(_Section):
    base_url: str = Field(pattern=r"^https?://")
    token_file: Path = Path("~/.config/bbr/token")
    timeout: float = Field(default=10, gt=0)

    _token: SecretStr = PrivateAttr()

    @field_validator("base_url")
    @classmethod
    def _strip_base_url(cls, value: str) -> str:
        value = value.rstrip("/")
        if value.endswith("/api/v1"):
            raise ValueError("must not end with /api/v1, it's added automatically")
        return value

    @model_validator(mode="after")
    def _load_token(self) -> Self:
        """The token from the environment variable if set, else from `token_file`."""
        token = os.environ.get(TOKEN_ENV_VAR, "").strip()
        source = f"the {TOKEN_ENV_VAR} environment variable"

        if not token:
            path = self.token_file.expanduser()
            source = str(path)
            try:
                token = path.read_text(encoding="utf-8").strip()
            except FileNotFoundError:
                raise ValueError(f"token_file {path} not found, and {TOKEN_ENV_VAR} is not set") from None
            except OSError as e:
                raise ValueError(f"token_file {path} can't be read: {e.strerror}") from None

            # Other users on the Pi shouldn't be able to read it (POSIX permissions only).
            if os.name == "posix" and path.stat().st_mode & (stat.S_IRWXG | stat.S_IRWXO):
                log.warning("%s is readable by other users, restrict it with: chmod 600 %s", path, path)

        # Say where a bad token came from, never what it is.
        if not token:
            raise ValueError(f"the printer token in {source} is empty")
        if not token.startswith(TOKEN_PREFIX):
            raise ValueError(f"the printer token in {source} doesn't start with {TOKEN_PREFIX}")

        self._token = SecretStr(token)  # SecretStr: shows as ********** in logs and tracebacks
        return self

    @property
    def token(self) -> str:
        return self._token.get_secret_value()

    @property
    def api_url(self) -> str:
        return f"{self.base_url}/api/v1"


class LoopsConfig(_Section):
    heartbeat_interval: float = Field(default=10, gt=0, lt=SERVER_ONLINE_TIMEOUT)
    poll_interval: float = Field(default=5, gt=0)
    initial_backoff: float = Field(default=5, gt=0)
    max_backoff: float = Field(default=120, gt=0)

    @model_validator(mode="after")
    def _check_backoff(self) -> Self:
        if self.max_backoff < self.initial_backoff:
            raise ValueError("max_backoff must be at least initial_backoff")
        return self


class USBConfig(_Section):
    vendor_id: int = Field(ge=0, le=0xFFFF)
    product_id: int = Field(ge=0, le=0xFFFF)
    interface: int = Field(default=0, ge=0, le=0xFF)
    in_endpoint: int = Field(default=0x82, ge=0, le=0xFF)
    out_endpoint: int = Field(default=0x01, ge=0, le=0xFF)


class NetworkConfig(_Section):
    host: str = Field(min_length=1)
    port: int = Field(default=9100, ge=1, le=0xFFFF)


class SerialConfig(_Section):
    device: str = Field(min_length=1)
    baudrate: int = Field(default=9600, gt=0)


class PrinterConfig(_Section):
    connection: Literal["usb", "network", "serial"] = "usb"
    profile: str = "default"
    # Printable width in dots; the Renderer scales the templates (laid out at 576) to it.
    paper_width: int = Field(default=576, gt=0)
    cut: bool = True
    feed_lines: int = Field(default=3, ge=0)

    # Only the one matching `connection` is required; the others may stay in the file.
    usb: USBConfig | None = None
    network: NetworkConfig | None = None
    serial: SerialConfig | None = None

    @model_validator(mode="after")
    def _check_device(self) -> Self:
        if getattr(self, self.connection) is None:
            raise ValueError(f'connection is "{self.connection}" but there is no [printer.{self.connection}] section')
        return self

    @property
    def device(self) -> USBConfig | NetworkConfig | SerialConfig:
        """The settings of the connection in use."""
        return getattr(self, self.connection)


class RenderConfig(_Section):
    # The template's name is checked by the Renderer, which knows the templates directory.
    template: str = Field(default="receipt-short", min_length=1)
    dithering: bool = True
    timezone: str = "UTC"
    date_format: str = "%d %b %Y %H:%M"
    chromium_path: str | None = None  # None: the Chromium installed by `playwright install chromium`

    @field_validator("timezone")
    @classmethod
    def _check_timezone(cls, value: str) -> str:
        try:
            ZoneInfo(value)
        except (ZoneInfoNotFoundError, ValueError):
            raise ValueError(f'unknown time zone {value!r} (e.g. "Europe/Brussels")') from None
        return value


class LoggingConfig(_Section):
    level: Literal["DEBUG", "INFO", "WARNING", "ERROR"] = "INFO"

    @field_validator("level", mode="before")
    @classmethod
    def _upper(cls, value: object) -> object:
        return value.upper() if isinstance(value, str) else value


class Config(_Section):
    api: APIConfig
    loops: LoopsConfig = LoopsConfig()
    printer: PrinterConfig
    render: RenderConfig = RenderConfig()
    logging: LoggingConfig = LoggingConfig()

    @classmethod
    def load(cls, filepath: Path | str) -> Self:
        """Read and validate a config.toml.

        Args:
            filepath (Path | str): the filepath to config.toml.

        Returns:
            Self: the validated configuration, with the printer token loaded.

        Raises:
            ConfigError: if the file is missing, unreadable, not TOML or invalid; the message
                lists every problem as `[section] key: message`.
        """
        filepath = Path(filepath).expanduser()
        try:
            with filepath.open("rb") as f:
                data = tomllib.load(f)
        except FileNotFoundError:
            raise ConfigError(f"{filepath}: not found (copy config.example.toml to start)") from None
        except OSError as e:
            raise ConfigError(f"{filepath}: can't be read: {e.strerror}") from None
        except tomllib.TOMLDecodeError as e:
            raise ConfigError(f"{filepath}: invalid TOML: {e}") from None

        try:
            return cls.model_validate(data)
        except ValidationError as e:
            raise ConfigError(f"{filepath}:\n{_describe(e)}") from None


def _describe(error: ValidationError) -> str:
    """Format a validation error for humans.

    Args:
        error (ValidationError): pydantic's error, for the whole file.

    Returns:
        str: one indented line per problem, as `[section] key: message`.
    """
    lines = []
    for problem in error.errors(include_url=False, include_input=False):
        *tables, key = [str(part) for part in problem["loc"]] or ["(file)"]
        where = f"[{'.'.join(tables)}] {key}" if tables else f"[{key}]"
        message = problem["msg"].removeprefix("Value error, ")
        lines.append(f"  {where}: {message}")
    return "\n".join(lines)
