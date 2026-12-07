from datetime import datetime
from typing import Optional

import pytest

import formatting
from models import Chat, Message


def message(content: str = "hi", is_from_me: bool = False, media_type: Optional[str] = None) -> Message:
    return Message(timestamp=datetime(2024, 5, 1, 9, 5, 7), sender="123", content=content, is_from_me=is_from_me,
                   chat_jid="123@s.whatsapp.net", id="m1", chat_name="Bob", media_type=media_type)


def test_format_with_chat_info() -> None:
    assert formatting.format_message(message()) == "[2024-05-01 09:05:07] Chat: Bob From: 123: hi\n"


def test_format_without_chat_info_from_me_with_media() -> None:
    msg = message(is_from_me=True, media_type="audio", content="")
    assert formatting.format_message(msg, show_chat_info=False) == \
        "[2024-05-01 09:05:07] From: Me: [audio - Message ID: m1 - Chat JID: 123@s.whatsapp.net] \n"


def test_format_survives_name_lookup_error(monkeypatch: pytest.MonkeyPatch) -> None:
    def fail(jid: str) -> str:
        raise RuntimeError("boom")

    monkeypatch.setattr(formatting, "get_sender_name", fail)
    assert formatting.format_message(message()) == "[2024-05-01 09:05:07] Chat: Bob From: 123: hi\n"


def test_format_list() -> None:
    assert formatting.format_messages_list([]) == "No messages to display."
    assert formatting.format_messages_list([message(), message(content="bye")], show_chat_info=False) == \
        "[2024-05-01 09:05:07] From: 123: hi\n[2024-05-01 09:05:07] From: 123: bye\n"


def test_models_normalize_sqlite_booleans() -> None:
    assert message(is_from_me=1).is_from_me is True  # type: ignore[arg-type]
    assert Chat("1@g.us", "G", None, last_is_from_me=0).last_is_from_me is False  # type: ignore[arg-type]
    chat = Chat("1@s.whatsapp.net", "P", None)
    assert chat.last_is_from_me is None and not chat.is_group
    assert Chat("1@g.us", "G", None).is_group
