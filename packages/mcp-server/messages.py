"""Message and chat reads from the bridge SQLite database, which work with the bridge stopped."""
import sqlite3
import time
from datetime import datetime, timedelta
from typing import Any, Callable, Dict, List, Optional, Tuple

import db
from contacts import chat_name, expand_jids, sender_name
from formatting import format_message, format_messages_list
from models import Chat, Message, MessageContext

_MESSAGE_SELECT = """
    SELECT m.timestamp, m.sender, c.name AS chat_name, m.content, m.is_from_me, m.chat_jid, m.id, m.media_type,
           m.edited_at IS NOT NULL AS edited, m.deleted_at IS NOT NULL AS deleted, m.rowid
    FROM messages m LEFT JOIN chats c ON c.jid = m.chat_jid
"""

_CHAT_SELECT = """
    SELECT c.jid, c.name, c.last_message_time,
           m.content AS last_message, m.sender AS last_sender, m.is_from_me AS last_is_from_me
    FROM chats c
    LEFT JOIN messages m ON m.rowid = (SELECT rowid FROM messages WHERE chat_jid = c.jid ORDER BY timestamp DESC LIMIT 1)
"""


def _message(row: sqlite3.Row) -> Message:
    return Message(
        timestamp=datetime.fromisoformat(row["timestamp"]), sender=row["sender"], content=row["content"],
        is_from_me=row["is_from_me"], chat_jid=row["chat_jid"], id=row["id"],
        chat_name=chat_name(row["chat_jid"], row["chat_name"]), media_type=row["media_type"],
        edited=row["edited"], deleted=row["deleted"],
        sender_name=None if row["is_from_me"] else sender_name(row["sender"]),
    )


def _chat(row: sqlite3.Row, include_last_message: bool = True) -> Chat:
    last_time = row["last_message_time"]
    last = (row["last_message"], row["last_sender"], row["last_is_from_me"]) if include_last_message else ()
    return Chat(row["jid"], chat_name(row["jid"], row["name"]), datetime.fromisoformat(last_time) if last_time else None, *last)


def _stored_time_param(name: str, value: str) -> str:
    try:
        return db.stored_time(datetime.fromisoformat(value))
    except ValueError:
        raise ValueError(f"Invalid date format for '{name}': {value}. Please use ISO-8601 format.")


def list_messages(
    after: Optional[str] = None,
    before: Optional[str] = None,
    sender_phone_number: Optional[str] = None,
    chat_jid: Optional[str] = None,
    query: Optional[str] = None,
    limit: int = 20,
    page: int = 0,
    include_context: bool = True,
    context_before: int = 1,
    context_after: int = 1
) -> str:
    """Get WhatsApp messages matching specified criteria with optional context.

    Args:
        after: Optional ISO-8601 formatted string to only return messages after this date
        before: Optional ISO-8601 formatted string to only return messages before this date
        sender_phone_number: Optional phone number to filter messages by sender
        chat_jid: Optional chat JID to filter messages by chat
        query: Optional search term to filter messages by content
        limit: Maximum number of messages to return (default 20)
        page: Page number for pagination (default 0)
        include_context: Whether to include messages before and after matches (default True)
        context_before: Number of messages to include before each match (default 1)
        context_after: Number of messages to include after each match (default 1)
    """
    where: List[str] = []
    params: List[Any] = []
    if after:
        where.append("m.timestamp > ?")
        params.append(_stored_time_param("after", after))
    if before:
        where.append("m.timestamp < ?")
        params.append(_stored_time_param("before", before))
    if sender_phone_number:
        where.append("m.sender = ?")
        params.append(sender_phone_number)
    if chat_jid:
        where.append("m.chat_jid = ?")
        params.append(chat_jid)
    if query:
        where.append("LOWER(m.content) LIKE LOWER(?)")
        params.append(f"%{query}%")

    sql = _MESSAGE_SELECT
    if where:
        sql += " WHERE " + " AND ".join(where)
    rows = db.messages(sql + " ORDER BY m.timestamp DESC LIMIT ? OFFSET ?", params + [limit, page * limit])
    result = [_message(row) for row in rows]

    if include_context:
        with_context: List[Message] = []
        for msg in result:
            context = get_message_context(msg.id, context_before, context_after, msg.chat_jid)
            with_context += context.before + [context.message] + context.after
        result = with_context
    return format_messages_list(result)


def get_message_context(
    message_id: str,
    before: int = 5,
    after: int = 5,
    chat_jid: Optional[str] = None
) -> MessageContext:
    """Get context around a specific WhatsApp message.

    Args:
        message_id: The ID of the message to get context for
        before: Number of messages to include before the target message (default 5)
        after: Number of messages to include after the target message (default 5)
        chat_jid: Optional chat JID of the message, needed when the same ID exists in more than one chat
    """
    sql, params = _MESSAGE_SELECT + " WHERE m.id = ?", [message_id]
    if chat_jid:
        sql, params = sql + " AND m.chat_jid = ?", params + [chat_jid]
    rows = db.messages(sql, params)
    if not rows:
        raise ValueError(f"Message with ID {message_id} not found")
    target = _message(rows[0])
    chat_jid, timestamp = rows[0]["chat_jid"], rows[0]["timestamp"]

    earlier = db.messages(_MESSAGE_SELECT + " WHERE m.chat_jid = ? AND m.timestamp < ? ORDER BY m.timestamp DESC LIMIT ?",
                          (chat_jid, timestamp, before))
    later = db.messages(_MESSAGE_SELECT + " WHERE m.chat_jid = ? AND m.timestamp > ? ORDER BY m.timestamp ASC LIMIT ?",
                        (chat_jid, timestamp, after))
    return MessageContext(message=target, before=[_message(r) for r in earlier], after=[_message(r) for r in later])


def list_chats(
    query: Optional[str] = None,
    limit: int = 20,
    page: int = 0,
    include_last_message: bool = True,
    sort_by: str = "last_active"
) -> List[Chat]:
    """Get WhatsApp chats matching specified criteria.

    Args:
        query: Optional search term to filter chats by name or JID
        limit: Maximum number of chats to return (default 20)
        page: Page number for pagination (default 0)
        include_last_message: Whether to include the last message in each chat (default True)
        sort_by: Field to sort results by, either "last_active" or "name" (default "last_active")
    """
    sql = _CHAT_SELECT
    params: List[Any] = []
    if query:
        sql += " WHERE (LOWER(c.name) LIKE LOWER(?) OR c.jid LIKE ?)"
        params += [f"%{query}%", f"%{query}%"]
    sql += " ORDER BY " + ("c.last_message_time DESC" if sort_by == "last_active" else "c.name")
    rows = db.messages(sql + " LIMIT ? OFFSET ?", params + [limit, page * limit])
    return [_chat(row, include_last_message) for row in rows]


def get_contact_chats(jid: str, limit: int = 20, page: int = 0) -> List[Chat]:
    """Get all WhatsApp chats involving the contact.

    Args:
        jid: The contact's JID to search for
        limit: Maximum number of chats to return (default 20)
        page: Page number for pagination (default 0)
    """
    rows = db.messages(_CHAT_SELECT + """
        WHERE c.jid IN (SELECT chat_jid FROM messages WHERE sender = ? OR chat_jid = ?)
        ORDER BY c.last_message_time DESC
        LIMIT ? OFFSET ?
    """, (jid, jid, limit, page * limit))
    return [_chat(row) for row in rows]


def get_last_interaction(jid: str) -> Optional[str]:
    """Get most recent WhatsApp message involving the contact.

    Args:
        jid: The JID of the contact to search for
    """
    rows = db.messages(_MESSAGE_SELECT + " WHERE m.sender = ? OR m.chat_jid = ? ORDER BY m.timestamp DESC LIMIT 1",
                       (jid, jid))
    return format_message(_message(rows[0])) if rows else None


def get_chat(chat_jid: str, include_last_message: bool = True) -> Optional[Chat]:
    """Get WhatsApp chat metadata by JID.

    Args:
        chat_jid: The JID of the chat to retrieve
        include_last_message: Whether to include the last message (default True)
    """
    rows = db.messages(_CHAT_SELECT + " WHERE c.jid = ?", (chat_jid,))
    return _chat(rows[0], include_last_message) if rows else None


def get_direct_chat_by_contact(sender_phone_number: str) -> Optional[Chat]:
    """Get WhatsApp chat metadata by sender phone number.

    Args:
        sender_phone_number: The phone number to search for
    """
    rows = db.messages(_CHAT_SELECT + " WHERE c.jid LIKE ? AND c.jid NOT LIKE '%@g.us' LIMIT 1",
                       (f"%{sender_phone_number}%",))
    return _chat(rows[0]) if rows else None


def list_unread_chats(limit: int = 20) -> List[Dict[str, Any]]:
    """List chats with unread incoming messages, most recent first.

    A chat counts as read up to the owner's last read receipt (reading on the phone)
    or the owner's last sent message in it, whichever is later.

    Args:
        limit: Maximum number of chats to return (default 20)
    """
    rows = db.messages("""
        SELECT u.chat_jid, c.name, COUNT(*), MAX(u.timestamp) AS last
        FROM unread_messages u LEFT JOIN chats c ON c.jid = u.chat_jid
        GROUP BY u.chat_jid
        ORDER BY last DESC
        LIMIT ?
    """, (limit,))
    return [{"jid": jid, "name": chat_name(jid, name), "unread_count": n, "last_message_time": last}
            for jid, name, n, last in rows]


def start_cursor() -> str:
    """Opaque cursor "<rowid>|<since>" that skips everything already in the database."""
    try:
        last_rowid = db.messages("SELECT COALESCE(MAX(rowid), 0) FROM messages")[0][0]
    except sqlite3.Error:
        # Before the bridge's first start there is no database yet: everything it stores later is new.
        last_rowid = 0
    # 10 minutes back so a message sent just before the cursor but delivered after it is not lost.
    return f"{last_rowid}|{db.stored_time(datetime.now() - timedelta(minutes=10))}"


def fetch_new_messages(chat_jids: Optional[List[str]], cursor: str) -> Tuple[List[Message], str]:
    """Incoming messages after the cursor, optionally limited to chats (a person's phone/@lid pair counts as one)."""
    try:
        rowid_text, since = cursor.split('|', 1)
        last_rowid = int(rowid_text)
    except ValueError:
        raise ValueError(f"Invalid cursor: {cursor}")

    sql = _MESSAGE_SELECT + " WHERE m.rowid > ? AND m.timestamp >= ? AND m.is_from_me = 0 AND m.deleted_at IS NULL"
    params: List[Any] = [last_rowid, since]
    if chat_jids is not None:
        wanted = expand_jids(chat_jids)
        sql += f" AND m.chat_jid IN ({','.join('?' * len(wanted))})"
        params += wanted
    rows = db.messages(sql + " ORDER BY m.rowid", params)
    if rows:
        last_rowid = rows[-1]["rowid"]
    return [_message(row) for row in rows], f"{last_rowid}|{since}"


def wait_for_messages(
    chat_jids: Optional[List[str]] = None,
    timeout_seconds: float = 50,
    cursor: Optional[str] = None,
    poll_interval: float = 1.0,
    sleep: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
) -> Dict[str, Any]:
    """Poll until incoming messages arrive or the timeout passes; the returned cursor resumes from there."""
    cursor = cursor or start_cursor()
    deadline = clock() + timeout_seconds
    while True:
        found, cursor = fetch_new_messages(chat_jids, cursor)
        if found or clock() >= deadline:
            break
        sleep(poll_interval)
    return {"messages": [m.to_json() for m in found], "cursor": cursor, "timed_out": not found}
