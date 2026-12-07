import sqlite3
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path
from typing import Any, Dict, List, Optional

import pytest
import requests

import bridge
import contacts
import messages

ALICE = "5511999990001@s.whatsapp.net"
BOB = "5511999990002@s.whatsapp.net"
FAMILY = "120363000000000001@g.us"
LID_CHAT = "123456789012345@lid"


def ts(hour: int) -> str:
    # The bridge stores local time with its offset; list_messages converts its filters to the same form.
    return datetime(2024, 5, 1, hour, 0, 0).astimezone().isoformat(sep=" ")


# Copied from packages/bridge/store.go, including the columns added by ALTER TABLE.
MESSAGES_SCHEMA = """
CREATE TABLE chats (
    jid TEXT PRIMARY KEY,
    name TEXT,
    last_message_time TIMESTAMP,
    last_read TIMESTAMP
);
CREATE TABLE messages (
    id TEXT,
    chat_jid TEXT,
    sender TEXT,
    content TEXT,
    timestamp TIMESTAMP,
    is_from_me BOOLEAN,
    media_type TEXT,
    filename TEXT,
    url TEXT,
    media_key BLOB,
    file_sha256 BLOB,
    file_enc_sha256 BLOB,
    file_length INTEGER,
    edited_at TIMESTAMP,
    deleted_at TIMESTAMP,
    PRIMARY KEY (id, chat_jid),
    FOREIGN KEY (chat_jid) REFERENCES chats(jid)
);
CREATE TABLE polls (id TEXT PRIMARY KEY, chat_jid TEXT, question TEXT, options TEXT, created_at TIMESTAMP);
CREATE TABLE poll_votes (poll_id TEXT, voter TEXT, voter_alt TEXT, options TEXT, voted_at TIMESTAMP, PRIMARY KEY (poll_id, voter));
CREATE INDEX idx_messages_chat_ts ON messages(chat_jid, timestamp);
"""

# The subset of the whatsmeow store schema that contacts.py reads.
SESSION_SCHEMA = """
CREATE TABLE whatsmeow_contacts (
    our_jid TEXT,
    their_jid TEXT,
    first_name TEXT,
    full_name TEXT,
    push_name TEXT,
    business_name TEXT,
    PRIMARY KEY (our_jid, their_jid)
);
CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT UNIQUE NOT NULL);
"""

CHATS = [
    (ALICE, "Alice", ts(12), ts(10)),
    (BOB, "Bob", None, None),
    (FAMILY, "Family", ts(14), None),
    (LID_CHAT, None, ts(15), None),
]

MESSAGES = [
    ("m1", ALICE, "5511999990001", "hello there", ts(10), 0, None),
    ("m2", ALICE, "5511000000000", "hi Alice", ts(11), 1, None),
    ("m3", ALICE, "5511999990001", "look at this", ts(12), 0, "image"),
    ("g1", FAMILY, "5511999990001", "group hello", ts(13), 0, None),
    ("g2", FAMILY, "5511999990003", "dinner at eight", ts(14), 0, None),
    ("l1", LID_CHAT, "123456789012345", "from a lid", ts(15), 0, None),
]

OWN = "5511000000000@s.whatsapp.net"
SESSION_CONTACTS = [
    (OWN, "5511999990003@s.whatsapp.net", "Carol", "Carol Smith", "carol", ""),
    (OWN, "5511999990004@s.whatsapp.net", None, "", "Dave", None),
    (OWN, "5511999990005@s.whatsapp.net", None, None, "", "Eve Shop"),
]


@pytest.fixture(autouse=True)
def isolate(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    missing = str(tmp_path / "missing" / "x.db")
    for module in (contacts, messages):
        monkeypatch.setattr(module, "MESSAGES_DB_PATH", missing)
    monkeypatch.setattr(contacts, "SESSION_DB_PATH", missing)
    monkeypatch.setattr(bridge, "TOKEN_PATH", str(tmp_path / "api_token"))
    monkeypatch.setattr(bridge, "READ_ONLY", False)

    def no_network(*args: Any, **kwargs: Any) -> None:
        raise AssertionError("tests must not contact the bridge")

    monkeypatch.setattr(requests, "post", no_network)
    monkeypatch.setattr(requests, "get", no_network)


@pytest.fixture
def messages_db(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> str:
    path = str(tmp_path / "messages.db")
    conn = sqlite3.connect(path)
    conn.executescript(MESSAGES_SCHEMA)
    conn.executemany("INSERT INTO chats VALUES (?, ?, ?, ?)", CHATS)
    conn.executemany(
        "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me, media_type) VALUES (?, ?, ?, ?, ?, ?, ?)",
        MESSAGES,
    )
    conn.commit()
    conn.close()
    monkeypatch.setattr(contacts, "MESSAGES_DB_PATH", path)
    monkeypatch.setattr(messages, "MESSAGES_DB_PATH", path)
    return path


@pytest.fixture
def session_db(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> str:
    path = str(tmp_path / "whatsapp.db")
    conn = sqlite3.connect(path)
    conn.executescript(SESSION_SCHEMA)
    conn.executemany("INSERT INTO whatsmeow_contacts VALUES (?, ?, ?, ?, ?, ?)", SESSION_CONTACTS)
    conn.execute("INSERT INTO whatsmeow_lid_map VALUES ('123456789012345', '5511999990005')")
    conn.commit()
    conn.close()
    monkeypatch.setattr(contacts, "SESSION_DB_PATH", path)
    return path


@pytest.fixture
def broken_db(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    path = str(tmp_path / "empty.db")
    sqlite3.connect(path).close()
    monkeypatch.setattr(contacts, "MESSAGES_DB_PATH", path)
    monkeypatch.setattr(contacts, "SESSION_DB_PATH", path)
    monkeypatch.setattr(messages, "MESSAGES_DB_PATH", path)


class FakeResponse:
    def __init__(self, status_code: int = 200, body: Any = None, text: str = "",
                 content_type: str = "application/json") -> None:
        self.status_code = status_code
        self.body = body
        self.text = text
        self.headers = {"Content-Type": content_type}

    def json(self) -> Any:
        return self.body


@dataclass
class FakeBridge:
    posts: List[Dict[str, Any]] = field(default_factory=list)
    response: FakeResponse = field(default_factory=lambda: FakeResponse(body={"success": True, "message": "done"}))
    health: Dict[str, Any] = field(default_factory=lambda: {"logged_in": True, "connected": True})
    error: Optional[Exception] = None

    def post(self, url: str, json: Dict[str, Any], headers: Dict[str, str], timeout: float) -> FakeResponse:
        self.posts.append({"url": url, "json": json, "headers": headers, "timeout": timeout})
        if self.error:
            raise self.error
        return self.response

    def get(self, url: str, timeout: float) -> FakeResponse:
        if self.error:
            raise self.error
        return FakeResponse(body=self.health)


@pytest.fixture
def fake_bridge(monkeypatch: pytest.MonkeyPatch) -> FakeBridge:
    fake = FakeBridge()
    monkeypatch.setattr(requests, "post", fake.post)
    monkeypatch.setattr(requests, "get", fake.get)
    return fake
