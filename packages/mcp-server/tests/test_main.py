import asyncio
import sys
from pathlib import Path
from typing import Any, List, Optional

import pytest

import main
from conftest import ALICE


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


def test_declares_channel_capability() -> None:
    assert main.initialization_options().capabilities.experimental == {"claude/channel": {}}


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
