from datetime import datetime
from uuid import UUID

from pydantic import BaseModel


class Message(BaseModel):
    id: UUID
    sequence_number: int
    sender_name: str
    sender_location: str | None = None
    source: str
    printer_id: UUID
    content: str
    created_at: datetime
