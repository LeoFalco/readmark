"""Structures returned by the SQLite reads."""
from dataclasses import dataclass
from datetime import datetime
from typing import List, Optional


@dataclass
class Message:
    timestamp: datetime
    sender: str
    content: str
    is_from_me: bool
    chat_jid: str
    id: str
    chat_name: Optional[str] = None
    media_type: Optional[str] = None
    edited: bool = False
    deleted: bool = False
    sender_name: Optional[str] = None

    def __post_init__(self):
        # SQLite returns 0/1; the MCP client should receive true/false.
        self.is_from_me = bool(self.is_from_me)
        self.edited = bool(self.edited)
        self.deleted = bool(self.deleted)


@dataclass
class Chat:
    jid: str
    name: Optional[str]
    last_message_time: Optional[datetime]
    last_message: Optional[str] = None
    last_sender: Optional[str] = None
    last_is_from_me: Optional[bool] = None

    def __post_init__(self):
        if self.last_is_from_me is not None:
            self.last_is_from_me = bool(self.last_is_from_me)

    @property
    def is_group(self) -> bool:
        """Determine if chat is a group based on JID pattern."""
        return self.jid.endswith("@g.us")


@dataclass
class Contact:
    phone_number: str
    name: Optional[str]
    jid: str


@dataclass
class MessageContext:
    message: Message
    before: List[Message]
    after: List[Message]
