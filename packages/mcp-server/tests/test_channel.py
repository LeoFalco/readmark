import asyncio
import sqlite3
from datetime import datetime
from typing import Any, Dict, List

import pytest
from mcp.types import JSONRPCNotification

import channel
from conftest import ALICE, FAMILY
from models import Message


class FakeSession:
    def __init__(self) -> None:
        self.sent: List[Any] = []

    async def send_message(self, message: Any) -> None:
        self.sent.append(message)


@pytest.fixture
def anyio_backend() -> str:
    return "asyncio"


@pytest.fixture(autouse=True)
def stop_watcher():
    yield
    channel.watcher.unwatch()


def insert_incoming(db_path: str, chat_jid: str, content: str) -> None:
    conn = sqlite3.connect(db_path)
    conn.execute(
        "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me, media_type) VALUES (?, ?, ?, ?, ?, 0, NULL)",
        (f"{chat_jid}-{content}", chat_jid, "5511999990001", content, datetime.now().astimezone().isoformat(sep=" ", timespec="seconds")),
    )
    conn.commit()
    conn.close()


def params_of(session_message: Any) -> Dict[str, Any]:
    root = session_message.message.root
    assert isinstance(root, JSONRPCNotification)
    assert root.params is not None
    return root.params


def contents(session: FakeSession) -> List[str]:
    return [params_of(m)["content"] for m in session.sent]


async def settle() -> None:
    await asyncio.sleep(0.1)


def test_notification_shape() -> None:
    when = datetime(2024, 5, 1, 12, 0, 0)
    n = channel.channel_notification(Message(timestamp=when, sender="5511999990001", content="oi", is_from_me=False,
                                             chat_jid=ALICE, id="x1", chat_name="Alice", sender_name="Alice"))
    root = n.message.root
    assert isinstance(root, JSONRPCNotification)
    assert root.method == "notifications/claude/channel"
    assert root.params == {"content": "oi", "meta": {"chat_jid": ALICE, "chat_name": "Alice", "sender": "5511999990001",
                                                     "sender_name": "Alice",
                                                     "message_id": "x1", "timestamp": when.isoformat()}}


def test_notification_without_text_or_names() -> None:
    n = channel.channel_notification(Message(timestamp=datetime(2024, 5, 1), sender="1", content="", is_from_me=False,
                                             chat_jid=ALICE, id="x2", media_type="image"))
    params = params_of(n)
    assert params["content"] == "[image]"
    assert params["meta"]["chat_name"] == "" and params["meta"]["sender_name"] == ""


@pytest.mark.anyio
async def test_emits_only_watched_chats(messages_db: str) -> None:
    session = FakeSession()
    await channel.watcher.watch(session, [ALICE], interval=0.01)
    insert_incoming(messages_db, ALICE, "from alice")
    insert_incoming(messages_db, FAMILY, "from family")
    await settle()
    assert contents(session) == ["from alice"]


@pytest.mark.anyio
async def test_rewatch_replaces_chats(messages_db: str) -> None:
    session = FakeSession()
    await channel.watcher.watch(session, [ALICE], interval=0.01)
    first = channel.watcher._task
    await channel.watcher.watch(session, [FAMILY], interval=0.01)
    assert channel.watcher.chat_jids == [FAMILY]
    insert_incoming(messages_db, ALICE, "from alice")
    insert_incoming(messages_db, FAMILY, "from family")
    await settle()
    assert first is not None and first.cancelled()
    assert contents(session) == ["from family"]


@pytest.mark.anyio
async def test_unwatch_stops(messages_db: str) -> None:
    session = FakeSession()
    await channel.watcher.watch(session, [ALICE], interval=0.01)
    channel.watcher.unwatch()
    insert_incoming(messages_db, ALICE, "late")
    await settle()
    assert session.sent == [] and channel.watcher.chat_jids == []


@pytest.mark.anyio
async def test_database_error_stays_off_stdout(broken_db: None, capsys: pytest.CaptureFixture) -> None:
    session = FakeSession()
    await channel.watcher.watch(session, [ALICE], interval=0.01)
    await settle()
    captured = capsys.readouterr()
    assert captured.out == "" and "Database error" in captured.err


@pytest.mark.anyio
async def test_loop_survives_send_failure(messages_db: str, capsys: pytest.CaptureFixture) -> None:
    class FailingOnce(FakeSession):
        async def send_message(self, message: Any) -> None:
            if not self.sent:
                self.sent.append(None)
                raise RuntimeError("boom")
            await super().send_message(message)

    session = FailingOnce()
    await channel.watcher.watch(session, [ALICE], interval=0.01)
    insert_incoming(messages_db, ALICE, "one")
    await settle()
    insert_incoming(messages_db, ALICE, "two")
    await settle()
    assert "boom" in capsys.readouterr().err
    assert [m.message.root.params["content"] for m in session.sent[1:]] == ["two"]
