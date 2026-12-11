import asyncio
import sys
from pathlib import Path
from typing import Any, List, Optional

import pytest

import main
from conftest import ALICE, BOB, FAMILY, LID_CHAT, FakeBridge, FakeResponse


def test_registers_every_tool() -> None:
    names = {tool.name for tool in asyncio.run(main.mcp.list_tools())}
    assert names == {
        "search_contacts", "list_messages", "list_chats", "get_chat", "get_direct_chat_by_contact",
        "get_contact_chats", "get_last_interaction", "get_message_context", "send_message", "send_file",
        "send_audio_message", "download_media", "transcribe_audio", "list_unread_chats", "mark_chat_read",
        "send_reaction", "edit_message", "delete_message", "forward_message", "add_group_participants", "send_poll", "get_poll_votes",
        "get_group_participants",
        "check_whatsapp_numbers",
        "request_chat_history",
        "set_typing", "get_last_seen",
        "wait_for_messages", "watch_chats", "unwatch_chats",
    }


@pytest.mark.usefixtures("messages_db")
def test_wait_for_messages_tool() -> None:
    assert asyncio.run(main.wait_for_messages([ALICE], timeout_seconds=0))["timed_out"] is True


def test_watch_chats_rejects_empty() -> None:
    assert asyncio.run(main.watch_chats([], None))["success"] is False  # type: ignore[arg-type]


def test_watch_chats_and_unwatch(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: List[Any] = []

    async def fake_watch(session: Any, chat_jids: List[str], interval: float = 1.0) -> None:
        calls.append((session, chat_jids))

    monkeypatch.setattr(main.watcher, "watch", fake_watch)
    result = asyncio.run(main.watch_chats([ALICE], type("Ctx", (), {"session": "S"})()))  # type: ignore[arg-type]
    assert result["success"] is True and result["watching"] == [ALICE] and calls == [("S", [ALICE])]
    assert main.unwatch_chats() == {"success": True}


def test_declares_channel_capability() -> None:
    assert main.initialization_options().capabilities.experimental == {"claude/channel": {}}


def test_instructions_explain_waiting() -> None:
    assert "watch_chats" in (main.mcp.instructions or "") and "watch.py" in (main.mcp.instructions or "")


@pytest.mark.usefixtures("messages_db", "session_db")
def test_read_tools() -> None:
    assert [c.jid for c in main.search_contacts("Alice")] == [ALICE]
    assert "From: Me: hi Alice" in main.list_messages(chat_jid=ALICE, include_context=False)
    assert [c.jid for c in main.list_chats(query="Family")] == [FAMILY]
    chat = main.get_chat(BOB)
    assert chat is not None and chat.name == "Bob"
    direct = main.get_direct_chat_by_contact("5511999990001")
    assert direct is not None and direct.jid == ALICE
    assert {c.jid for c in main.get_contact_chats("5511999990003")} == {FAMILY}
    assert main.get_last_interaction(LID_CHAT) == "[2024-05-01 15:00:00] From: Eve Shop: from a lid\n"
    assert [m.id for m in main.get_message_context("g2", 1, 1).before] == ["g1"]
    assert [c["jid"] for c in main.list_unread_chats(2)] == [LID_CHAT, FAMILY]


def test_send_message(fake_bridge: FakeBridge) -> None:
    assert main.send_message("123", "hi", reply_to="m1") == {"success": True, "message": "done"}
    assert fake_bridge.posts[0]["json"] == {"recipient": "123", "message": "hi", "reply_to": "m1"}


def test_send_message_requires_recipient(fake_bridge: FakeBridge) -> None:
    assert main.send_message("", "hi") == {"success": False, "message": "Recipient must be provided"}
    assert fake_bridge.posts == []


def test_media_tools(tmp_path: Path, fake_bridge: FakeBridge) -> None:
    media = tmp_path / "voice.ogg"
    media.write_bytes(b"x")
    assert main.send_file("123", str(media)) == {"success": True, "message": "done"}
    assert main.send_audio_message("123", str(media)) == {"success": True, "message": "done"}
    assert [p["json"]["media_path"] for p in fake_bridge.posts] == [str(media), str(media)]


def test_bridge_tools(fake_bridge: FakeBridge) -> None:
    ok = {"success": True, "message": "done"}
    assert main.mark_chat_read(ALICE) == ok
    assert main.send_reaction(ALICE, "m1", "👍") == ok
    assert main.edit_message(ALICE, "m2", "hi") == ok
    assert main.delete_message(ALICE, "m2") == ok
    assert main.forward_message(ALICE, "m1", "5511") == ok
    assert main.add_group_participants(FAMILY, ["5511"]) == ok
    assert main.send_poll(FAMILY, "Lunch?", ["yes", "no"]) == ok
    assert main.get_poll_votes(FAMILY) == ok
    assert main.get_group_participants(FAMILY) == ok
    assert main.check_whatsapp_numbers(["5511"]) == ok
    assert main.request_chat_history(FAMILY) == ok
    assert main.set_typing(ALICE) == ok
    assert main.get_last_seen("5511") == ok
    assert [p["url"].rsplit("/", 1)[1] for p in fake_bridge.posts] == [
        "mark_read", "react", "edit", "delete", "forward", "group_add", "poll", "poll_votes", "group_info", "check_numbers",
        "request_history", "typing", "last_seen",
    ]
    assert fake_bridge.posts[-3]["json"] == {"chat_jid": FAMILY, "count": 50}
    assert fake_bridge.posts[-3]["timeout"] == 60


def test_download_media(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(body={"success": True, "path": "/media/a.jpg"})
    assert main.download_media("m3", ALICE) == {
        "success": True, "message": "Media downloaded successfully", "file_path": "/media/a.jpg",
    }
    fake_bridge.response = FakeResponse(body={"success": False, "message": "expired"})
    assert main.download_media("m3", ALICE) == {"success": False, "message": "Failed to download media"}


class Segment:
    def __init__(self, text: str) -> None:
        self.text = text


class FakeModel:
    def __init__(self, error: Optional[Exception] = None) -> None:
        self.error = error
        self.calls: List[Any] = []

    def transcribe(self, path: str, language: str):
        self.calls.append((path, language))
        if self.error:
            raise self.error
        return iter([Segment(" Hello"), Segment(" world ")]), None


@pytest.fixture
def downloaded(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(main, "whatsapp_download_media", lambda message_id, chat_jid: "/media/a.ogg")


@pytest.mark.usefixtures("downloaded")
def test_transcribe_audio(monkeypatch: pytest.MonkeyPatch) -> None:
    model = FakeModel()
    monkeypatch.setattr(main, "whisper_model", lambda: model)
    assert main.transcribe_audio("m1", ALICE) == {"success": True, "text": "Hello world", "file_path": "/media/a.ogg"}
    assert model.calls == [("/media/a.ogg", "pt")]


@pytest.mark.usefixtures("downloaded")
def test_transcribe_audio_failure(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(main, "whisper_model", lambda: FakeModel(RuntimeError("corrupt")))
    assert main.transcribe_audio("m1", ALICE) == {
        "success": False, "message": "Transcription failed: corrupt", "file_path": "/media/a.ogg",
    }


def test_transcribe_audio_download_failure(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(main, "whatsapp_download_media", lambda message_id, chat_jid: None)
    assert main.transcribe_audio("m1", ALICE) == {"success": False, "message": "Failed to download the audio"}


def test_run_stdio_passes_channel_capability(monkeypatch: pytest.MonkeyPatch) -> None:
    import contextlib
    seen: List[Any] = []

    @contextlib.asynccontextmanager
    async def fake_stdio():
        yield "read", "write"

    async def fake_run(read: Any, write: Any, options: Any) -> None:
        seen.append((read, write, options.capabilities.experimental, sys.stdout is sys.stderr))

    monkeypatch.setattr(main, "stdio_server", fake_stdio)
    monkeypatch.setattr(main.mcp._mcp_server, "run", fake_run)
    before = sys.stdout
    asyncio.run(main.run_stdio())
    assert seen == [("read", "write", {"claude/channel": {}}, True)]
    assert sys.stdout is before
