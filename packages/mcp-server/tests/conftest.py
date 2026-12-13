import sqlite3
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path
from typing import Any, Dict, List, Optional

import pytest
import requests

import config
import db

ALICE = "5511999990001@s.whatsapp.net"
BOB = "5511999990002@s.whatsapp.net"
FAMILY = "120363000000000001@g.us"
LID_CHAT = "123456789012345@lid"


def ts(hour: int) -> str:
    # The bridge stores local time with its offset; list_messages converts its filters to the same form.
    return datetime(2024, 5, 1, hour, 0, 0).astimezone().isoformat(sep=" ")


# The schema the bridge creates, so the reads are tested against the real tables and views.
MESSAGES_SCHEMA = (Path(__file__).resolve().parents[2] / "bridge" / "schema.sql").read_text()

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


def insert_incoming(db_path: str, chat_jid: str, content: str) -> None:
    """Store a message received now, as the bridge would."""
    conn = sqlite3.connect(db_path)
    conn.execute(
        "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, 0)",
        (f"{chat_jid}-{content}", chat_jid, "5511999990001", content, db.stored_time(datetime.now())),
    )
    conn.commit()
    conn.close()


@pytest.fixture(autouse=True)
def isolate(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    missing = str(tmp_path / "missing" / "x.db")
    monkeypatch.setattr(config, "MESSAGES_DB_PATH", missing)
    monkeypatch.setattr(config, "SESSION_DB_PATH", missing)
    monkeypatch.setattr(config, "TOKEN_PATH", str(tmp_path / "api_token"))
    monkeypatch.setattr(config, "READ_ONLY", False)

    def no_network(*args: Any, **kwargs: Any) -> None:
        raise AssertionError("tests must not contact the bridge")

    monkeypatch.setattr(requests, "post", no_network)


@pytest.fixture
def messages_db(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> str:
    path = str(tmp_path / "messages.db")
    conn = sqlite3.connect(path)
    conn.executescript(MESSAGES_SCHEMA)
    conn.executemany("INSERT INTO chats (jid, name, last_message_time, last_read) VALUES (?, ?, ?, ?)", CHATS)
    conn.executemany(
        "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me, media_type) VALUES (?, ?, ?, ?, ?, ?, ?)",
        MESSAGES,
    )
    conn.commit()
    conn.close()
    monkeypatch.setattr(config, "MESSAGES_DB_PATH", path)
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
    monkeypatch.setattr(config, "SESSION_DB_PATH", path)
    return path


@pytest.fixture
def broken_db(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    path = str(tmp_path / "empty.db")
    sqlite3.connect(path).close()
    monkeypatch.setattr(config, "MESSAGES_DB_PATH", path)
    monkeypatch.setattr(config, "SESSION_DB_PATH", path)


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
    error: Optional[Exception] = None

    def post(self, url: str, json: Dict[str, Any], headers: Dict[str, str], timeout: float) -> FakeResponse:
        self.posts.append({"url": url, "json": json, "headers": headers, "timeout": timeout})
        if self.error:
            raise self.error
        return self.response


@pytest.fixture
def fake_bridge(monkeypatch: pytest.MonkeyPatch) -> FakeBridge:
    fake = FakeBridge()
    monkeypatch.setattr(requests, "post", fake.post)
    return fake
