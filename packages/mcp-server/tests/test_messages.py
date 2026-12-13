import itertools
import sqlite3
from datetime import datetime

import pytest

import messages
from conftest import ALICE, BOB, FAMILY, LID_CHAT, ts


def lines(text: str) -> list:
    return text.splitlines()


def contents(text: str) -> list:
    return [line.rsplit("] ", 1)[-1].rsplit(": ", 1)[-1] for line in lines(text)]


@pytest.mark.usefixtures("messages_db")
class TestListMessages:
    def test_chat_without_context(self) -> None:
        assert lines(messages.list_messages(chat_jid=ALICE, include_context=False)) == [
            f"[2024-05-01 12:00:00] Chat: Alice From: Alice: [image - Message ID: m3 - Chat JID: {ALICE}] look at this",
            "[2024-05-01 11:00:00] Chat: Alice From: Me: hi Alice",
            "[2024-05-01 10:00:00] Chat: Alice From: Alice: hello there",
        ]

    @pytest.mark.usefixtures("session_db")
    def test_query_with_context(self) -> None:
        assert lines(messages.list_messages(query="DINNER")) == [
            "[2024-05-01 13:00:00] Chat: Family From: Alice: group hello",
            "[2024-05-01 14:00:00] Chat: Family From: Carol Smith: dinner at eight",
        ]

    def test_date_range(self) -> None:
        out = messages.list_messages(after="2024-05-01T11:30:00", before="2024-05-01T14:30:00", include_context=False)
        assert [line.split("] ")[0] for line in lines(out)] == [
            "[2024-05-01 14:00:00", "[2024-05-01 13:00:00", "[2024-05-01 12:00:00",
        ]

    def test_sender_filter(self) -> None:
        out = messages.list_messages(sender_phone_number="5511999990001", include_context=False)
        assert contents(out) == ["group hello", "look at this", "hello there"]

    def test_pagination(self) -> None:
        out = messages.list_messages(limit=2, page=1, include_context=False)
        assert contents(out) == ["group hello", "look at this"]

    def test_no_match(self) -> None:
        assert messages.list_messages(query="nothing like this") == "No messages to display."

    def test_invalid_date(self) -> None:
        with pytest.raises(ValueError, match="Invalid date format for 'after'"):
            messages.list_messages(after="yesterday")
        with pytest.raises(ValueError, match="Invalid date format for 'before'"):
            messages.list_messages(before="yesterday")

    def test_marks_edited_and_deleted(self, messages_db: str) -> None:
        conn = sqlite3.connect(messages_db)
        conn.execute("UPDATE messages SET content = 'hi Alice!', edited_at = ? WHERE id = 'm2'", (ts(11),))
        conn.execute("UPDATE messages SET content = '', deleted_at = ? WHERE id = 'm1'", (ts(10),))
        conn.commit()
        conn.close()
        assert lines(messages.list_messages(chat_jid=ALICE, limit=1, page=1)) == [
            "[2024-05-01 10:00:00] Chat: Alice From: Alice: [deleted] ",
            "[2024-05-01 11:00:00] Chat: Alice From: Me: [edited] hi Alice!",
            f"[2024-05-01 12:00:00] Chat: Alice From: Alice: [image - Message ID: m3 - Chat JID: {ALICE}] look at this",
        ]


@pytest.mark.usefixtures("messages_db")
class TestMessageContext:
    def test_neighbors_in_same_chat(self) -> None:
        context = messages.get_message_context("m2", before=1, after=1)
        assert context.message.id == "m2" and context.message.is_from_me is True
        assert [m.id for m in context.before] == ["m1"]
        assert [m.id for m in context.after] == ["m3"]
        assert context.after[0].media_type == "image"

    def test_limits(self) -> None:
        context = messages.get_message_context("m3", before=5, after=5)
        assert [m.id for m in context.before] == ["m2", "m1"]
        assert context.after == []

    def test_unknown_message(self) -> None:
        with pytest.raises(ValueError, match="not found"):
            messages.get_message_context("nope")


def test_context_stays_in_the_message_chat(messages_db: str) -> None:
    # One person's phone and @lid chats can hold the same message ID. This chat sorts before FAMILY,
    # so a lookup by ID alone finds the wrong copy first.
    conn = sqlite3.connect(messages_db)
    conn.execute("INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES ('g2', ?, 'x', 'same id', ?, 0)",
                 ("100000000000000@lid", ts(9)))
    conn.commit()
    conn.close()
    context = messages.get_message_context("g2", before=1, after=0, chat_jid=FAMILY)
    assert context.message.content == "dinner at eight" and [m.id for m in context.before] == ["g1"]
    assert "same id" not in messages.list_messages(chat_jid=FAMILY, query="dinner", context_before=1, context_after=0)


def test_chat_with_two_messages_at_the_last_time_is_listed_once(messages_db: str) -> None:
    conn = sqlite3.connect(messages_db)
    conn.execute("INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES ('m4', ?, 'x', 'same time', ?, 0)",
                 (ALICE, ts(12)))
    conn.commit()
    conn.close()
    assert [c.jid for c in messages.list_chats()].count(ALICE) == 1


@pytest.mark.usefixtures("messages_db")
class TestChats:
    def test_list_chats_by_activity(self) -> None:
        chats = messages.list_chats()
        assert [c.jid for c in chats] == [LID_CHAT, FAMILY, ALICE, BOB]
        alice = chats[2]
        assert alice.last_message == "look at this" and alice.last_is_from_me is False
        assert chats[3].last_message_time is None and chats[3].last_message is None

    def test_list_chats_by_name_and_page(self) -> None:
        assert [c.name for c in messages.list_chats(sort_by="name")] == [LID_CHAT, "Alice", "Bob", "Family"]
        assert [c.name for c in messages.list_chats(sort_by="name", limit=2, page=1)] == ["Bob", "Family"]

    @pytest.mark.parametrize("query, expected", [("FAM", [FAMILY]), ("@lid", [LID_CHAT])])
    def test_list_chats_query(self, query: str, expected: list) -> None:
        assert [c.jid for c in messages.list_chats(query=query)] == expected

    def test_list_chats_without_last_message(self) -> None:
        chats = messages.list_chats(include_last_message=False)
        assert [c.jid for c in chats] == [LID_CHAT, FAMILY, ALICE, BOB]
        assert all(c.last_message is None and c.last_is_from_me is None for c in chats)

    def test_get_chat(self) -> None:
        chat = messages.get_chat(ALICE)
        assert chat is not None
        assert (chat.name, chat.last_message, chat.last_sender) == ("Alice", "look at this", "5511999990001")
        assert chat.last_message_time is not None and chat.last_message_time.hour == 12

    def test_get_chat_without_last_message(self) -> None:
        chat = messages.get_chat(ALICE, include_last_message=False)
        assert chat is not None
        assert chat.name == "Alice" and chat.last_message is None

    def test_get_chat_unknown(self) -> None:
        assert messages.get_chat("nobody@s.whatsapp.net") is None

    def test_direct_chat_by_contact(self) -> None:
        chat = messages.get_direct_chat_by_contact("5511999990002")
        assert chat is not None and chat.jid == BOB and chat.last_message_time is None

    def test_direct_chat_excludes_groups(self) -> None:
        assert messages.get_direct_chat_by_contact("120363000000000001") is None

    def test_contact_chats(self) -> None:
        chats = messages.get_contact_chats("5511999990001")
        assert [(c.jid, c.last_message, c.last_sender) for c in chats] == [
            (FAMILY, "dinner at eight", "5511999990003"),
            (ALICE, "look at this", "5511999990001"),
        ]
        assert messages.get_contact_chats(BOB) == []

    def test_contact_chats_paginates_by_chat(self) -> None:
        pages = [[c.jid for c in messages.get_contact_chats("5511999990001", limit=1, page=p)] for p in range(3)]
        assert pages == [[FAMILY], [ALICE], []]

    def test_last_interaction(self) -> None:
        assert messages.get_last_interaction("5511999990001") == \
            "[2024-05-01 13:00:00] Chat: Family From: Alice: group hello\n"
        assert messages.get_last_interaction("nobody") is None

    def test_unread_chats(self) -> None:
        assert messages.list_unread_chats() == [
            {"jid": LID_CHAT, "name": LID_CHAT, "unread_count": 1, "last_message_time": ts(15)},
            {"jid": FAMILY, "name": "Family", "unread_count": 2, "last_message_time": ts(14)},
            {"jid": ALICE, "name": "Alice", "unread_count": 1, "last_message_time": ts(12)},
        ]

    @pytest.mark.usefixtures("session_db")
    def test_unread_chats_use_address_book_name_and_limit(self) -> None:
        assert messages.list_unread_chats(limit=1) == [
            {"jid": LID_CHAT, "name": "Eve Shop", "unread_count": 1, "last_message_time": ts(15)},
        ]

    def test_reply_marks_chat_read(self, messages_db: str) -> None:
        conn = sqlite3.connect(messages_db)
        conn.execute("INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, 1)",
                     ("g3", FAMILY, "5511000000000", "see you", ts(16)))
        conn.commit()
        conn.close()
        assert FAMILY not in [c["jid"] for c in messages.list_unread_chats()]


@pytest.mark.usefixtures("broken_db")
@pytest.mark.parametrize("read", [
    lambda: messages.list_messages(),
    lambda: messages.list_chats(),
    lambda: messages.get_contact_chats(ALICE),
    lambda: messages.get_last_interaction(ALICE),
    lambda: messages.get_chat(ALICE),
    lambda: messages.get_direct_chat_by_contact("5511"),
    lambda: messages.list_unread_chats(),
    lambda: messages.get_message_context("m1"),
    lambda: messages.fetch_new_messages(None, "5|2024-05-01 10:00:00+00:00"),
])
def test_database_errors_are_reported(read) -> None:
    with pytest.raises(sqlite3.Error):
        read()


def _now() -> str:
    return datetime.now().astimezone().isoformat(sep=" ", timespec="seconds")


def _insert(path: str, message_id: str, chat: str, sender: str, content: str, stamp: str, from_me: int = 0) -> None:
    conn = sqlite3.connect(path)
    conn.execute(
        "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, ?)",
        (message_id, chat, sender, content, stamp, from_me),
    )
    conn.commit()
    conn.close()


def _fake_clock():
    ticks = itertools.count()
    return lambda: float(next(ticks))


class TestFetchNewMessages:
    def test_only_messages_after_cursor(self, messages_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "n1", ALICE, "5511999990001", "new one", _now())
        found, next_cursor = messages.fetch_new_messages([ALICE], cursor)
        assert [m.id for m in found] == ["n1"]
        assert messages.fetch_new_messages([ALICE], next_cursor)[0] == []

    def test_reply_on_lid_counts_for_phone_chat(self, messages_db, session_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "n2", LID_CHAT, "123456789012345", "via lid", _now())
        found, _ = messages.fetch_new_messages(["5511999990005@s.whatsapp.net"], cursor)
        assert [(m.id, m.chat_name, m.sender_name) for m in found] == [("n2", "Eve Shop", "Eve Shop")]

    def test_digits_only_chat_name_is_ignored(self, messages_db, session_db) -> None:
        conn = sqlite3.connect(messages_db)
        conn.execute("UPDATE chats SET name = '5511000000000' WHERE jid = ?", (LID_CHAT,))
        conn.commit()
        conn.close()
        cursor = messages.start_cursor()
        _insert(messages_db, "n2", LID_CHAT, "123456789012345", "x", _now())
        assert messages.fetch_new_messages(None, cursor)[0][0].chat_name == "Eve Shop"

    def test_chat_name_falls_back_to_jid(self, messages_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "n2", LID_CHAT, "123456789012345", "x", _now())
        assert messages.fetch_new_messages(None, cursor)[0][0].chat_name == LID_CHAT

    def test_group_sender_lid_resolves_name(self, messages_db, session_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "g9", FAMILY, "123456789012345", "hi", _now())
        assert messages.fetch_new_messages([FAMILY], cursor)[0][0].sender_name == "Eve Shop"

    def test_skips_deleted_messages(self, messages_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "d1", ALICE, "5511999990001", "", _now())
        conn = sqlite3.connect(messages_db)
        conn.execute("UPDATE messages SET deleted_at = ? WHERE id = 'd1'", (_now(),))
        conn.commit()
        conn.close()
        assert messages.fetch_new_messages([ALICE], cursor)[0] == []

    def test_skips_own_messages(self, messages_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "n4", ALICE, "5511000000000", "mine", _now(), 1)
        assert messages.fetch_new_messages([ALICE], cursor)[0] == []

    def test_all_chats_when_none(self, messages_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "n5", ALICE, "5511999990001", "a", _now())
        _insert(messages_db, "n6", FAMILY, "5511999990003", "f", _now())
        assert [m.chat_jid for m in messages.fetch_new_messages(None, cursor)[0]] == [ALICE, FAMILY]

    def test_ignores_backfilled_history(self, messages_db) -> None:
        cursor = messages.start_cursor()
        _insert(messages_db, "old", ALICE, "5511999990001", "history", ts(9))
        assert messages.fetch_new_messages([ALICE], cursor)[0] == []

    def test_invalid_cursor(self) -> None:
        with pytest.raises(ValueError, match="Invalid cursor"):
            messages.fetch_new_messages(None, "abc")

    def test_cursor_before_the_database_exists(self) -> None:
        assert messages.start_cursor().startswith("0|")


class TestWaitForMessages:
    def test_returns_when_message_arrives(self, messages_db) -> None:
        def insert_on_sleep(seconds: float) -> None:
            _insert(messages_db, "n3", ALICE, "5511999990001", "late", _now())

        result = messages.wait_for_messages([ALICE], timeout_seconds=5, sleep=insert_on_sleep, clock=_fake_clock())
        assert [m["id"] for m in result["messages"]] == ["n3"] and result["timed_out"] is False
        assert isinstance(result["messages"][0]["timestamp"], str)

    def test_times_out(self, messages_db) -> None:
        result = messages.wait_for_messages([ALICE], timeout_seconds=3, sleep=lambda s: None, clock=_fake_clock())
        assert result["messages"] == [] and result["timed_out"] is True and result["cursor"]
