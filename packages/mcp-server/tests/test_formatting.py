from datetime import datetime
from typing import Optional

import formatting
from models import Chat, Message


def message(content: str = "hi", is_from_me: bool = False, media_type: Optional[str] = None) -> Message:
    return Message(timestamp=datetime(2024, 5, 1, 9, 5, 7), sender="123", content=content, is_from_me=is_from_me,
                   chat_jid="123@s.whatsapp.net", id="m1", chat_name="Bob", media_type=media_type)


def test_format_with_chat_info() -> None:
    assert formatting.format_message(message()) == "[2024-05-01 09:05:07] Chat: Bob From: 123: hi\n"


def test_format_from_me_with_media_and_no_chat_name() -> None:
    msg = message(is_from_me=True, media_type="audio", content="")
    msg.chat_name = None
    assert formatting.format_message(msg) == \
        "[2024-05-01 09:05:07] From: Me: [audio - Message ID: m1 - Chat JID: 123@s.whatsapp.net] \n"


def test_format_uses_sender_name() -> None:
    named = message()
    named.sender_name = "Bob"
    assert formatting.format_message(named) == "[2024-05-01 09:05:07] Chat: Bob From: Bob: hi\n"


def test_format_list() -> None:
    assert formatting.format_messages_list([]) == "No messages to display."
    assert formatting.format_messages_list([message(), message(content="bye")]) == \
        "[2024-05-01 09:05:07] Chat: Bob From: 123: hi\n[2024-05-01 09:05:07] Chat: Bob From: 123: bye\n"


def test_models_normalize_sqlite_booleans() -> None:
    assert message(is_from_me=1).is_from_me is True  # type: ignore[arg-type]
    assert Chat("1@g.us", "G", None, last_is_from_me=0).last_is_from_me is False  # type: ignore[arg-type]
    assert Chat("1@s.whatsapp.net", "P", None).last_is_from_me is None
