"""Strip control characters from messages before they're rendered and printed.

The server already does this when a message is sent (server/internal/messages/validators.go);
this is the same cleanup again on the printer, so that no message, whatever the server let
through, can carry ESC/POS commands or invisible tricks to the paper. The rules match the
server's:

  - "\\r\\n" and "\\r" become "\\n";
  - newlines are kept where allowed, up to a maximum; the extra ones become spaces;
  - control characters (Cc, which includes tab, ESC, GS, DLE...), format characters
    (Cf: zero-width spaces, bidi overrides...), lone surrogates (Cs) and the replacement
    character U+FFFD are removed.

    message = sanitize_message(api.claim_oldest())
"""

from __future__ import annotations

import unicodedata

from bbr_printer.models import Message

# Same as the server's ContentMaxNewLines (server/internal/messages/service.go).
CONTENT_MAX_NEWLINES = 10

_REMOVED_CATEGORIES = frozenset({"Cc", "Cf", "Cs"})
_REPLACEMENT_CHARACTER = "�"


def sanitize_text(text: str, allow_newlines: bool = False, max_newlines: int = CONTENT_MAX_NEWLINES) -> str:
    """Remove control and invisible characters from a text.

    Args:
        text (str): the text to clean.
        allow_newlines (bool): keep newlines (up to max_newlines); when False, every newline
            becomes a space.
        max_newlines (int): how many newlines to keep when allowed; the following ones become spaces.

    Returns:
        str: the cleaned text. Not trimmed: surrounding whitespace is left as is.
    """
    text = text.replace("\r\n", "\n").replace("\r", "\n")

    cleaned: list[str] = []
    newlines = 0
    for char in text:
        if char == "\n":
            if allow_newlines and newlines < max_newlines:
                newlines += 1
                cleaned.append(char)
            else:
                cleaned.append(" ")
        elif char == _REPLACEMENT_CHARACTER or unicodedata.category(char) in _REMOVED_CATEGORIES:
            continue
        else:
            cleaned.append(char)
    return "".join(cleaned)


def sanitize_message(message: Message) -> Message:
    """Clean every text of a message that could contain control or invisible characters.

    The content keeps its newlines (up to CONTENT_MAX_NEWLINES); the sender's name and
    location are single lines.

    Args:
        message (Message): the claimed message.

    Returns:
        Message: a copy of the message with its texts cleaned; the original is left unchanged.
    """
    location = message.sender_location
    return message.model_copy(
        update={
            "content": sanitize_text(message.content, allow_newlines=True),
            "sender_name": sanitize_text(message.sender_name),
            "sender_location": sanitize_text(location) if location is not None else None,
        }
    )
