"""Message and chat reads from the bridge SQLite database, which work with the bridge stopped."""
import sqlite3
import time
from dataclasses import asdict
from datetime import datetime, timedelta
from typing import Any, Callable, Dict, List, Optional, Tuple

from config import MESSAGES_DB_PATH
from contacts import contact_name, expand_jids
from formatting import format_message, format_messages_list
from models import Chat, Message, MessageContext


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
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        query_parts = ["SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.media_type, messages.edited_at IS NOT NULL, messages.deleted_at IS NOT NULL FROM messages"]
        query_parts.append("JOIN chats ON messages.chat_jid = chats.jid")
        where_clauses = []
        params = []

        if after:
            try:
                # Same format the bridge stores (local time with offset), otherwise the text comparison is wrong.
                after = datetime.fromisoformat(after).astimezone().isoformat(sep=' ', timespec='seconds')
            except ValueError:
                raise ValueError(f"Invalid date format for 'after': {after}. Please use ISO-8601 format.")

            where_clauses.append("messages.timestamp > ?")
            params.append(after)

        if before:
            try:
                before = datetime.fromisoformat(before).astimezone().isoformat(sep=' ', timespec='seconds')
            except ValueError:
                raise ValueError(f"Invalid date format for 'before': {before}. Please use ISO-8601 format.")

            where_clauses.append("messages.timestamp < ?")
            params.append(before)

        if sender_phone_number:
            where_clauses.append("messages.sender = ?")
            params.append(sender_phone_number)

        if chat_jid:
            where_clauses.append("messages.chat_jid = ?")
            params.append(chat_jid)

        if query:
            where_clauses.append("LOWER(messages.content) LIKE LOWER(?)")
            params.append(f"%{query}%")

        if where_clauses:
            query_parts.append("WHERE " + " AND ".join(where_clauses))

        offset = page * limit
        query_parts.append("ORDER BY messages.timestamp DESC")
        query_parts.append("LIMIT ? OFFSET ?")
        params.extend([limit, offset])

        cursor.execute(" ".join(query_parts), tuple(params))
        messages = cursor.fetchall()

        result = []
        for msg in messages:
            message = Message(
                timestamp=datetime.fromisoformat(msg[0]),
                sender=msg[1],
                chat_name=msg[2],
                content=msg[3],
                is_from_me=msg[4],
                chat_jid=msg[5],
                id=msg[6],
                media_type=msg[7], edited=msg[8], deleted=msg[9]
            )
            result.append(message)

        if include_context and result:
            messages_with_context = []
            for msg in result:
                context = get_message_context(msg.id, context_before, context_after)
                messages_with_context.extend(context.before)
                messages_with_context.append(context.message)
                messages_with_context.extend(context.after)

            return format_messages_list(messages_with_context, show_chat_info=True)

        return format_messages_list(result, show_chat_info=True)

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return ""
    finally:
        if conn:
            conn.close()


def get_message_context(
    message_id: str,
    before: int = 5,
    after: int = 5
) -> MessageContext:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        cursor.execute("""
            SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.chat_jid, messages.media_type, messages.edited_at IS NOT NULL, messages.deleted_at IS NOT NULL
            FROM messages
            JOIN chats ON messages.chat_jid = chats.jid
            WHERE messages.id = ?
        """, (message_id,))
        msg_data = cursor.fetchone()

        if not msg_data:
            raise ValueError(f"Message with ID {message_id} not found")

        target_message = Message(
            timestamp=datetime.fromisoformat(msg_data[0]),
            sender=msg_data[1],
            chat_name=msg_data[2],
            content=msg_data[3],
            is_from_me=msg_data[4],
            chat_jid=msg_data[5],
            id=msg_data[6],
            media_type=msg_data[8], edited=msg_data[9], deleted=msg_data[10]
        )

        cursor.execute("""
            SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.media_type, messages.edited_at IS NOT NULL, messages.deleted_at IS NOT NULL
            FROM messages
            JOIN chats ON messages.chat_jid = chats.jid
            WHERE messages.chat_jid = ? AND messages.timestamp < ?
            ORDER BY messages.timestamp DESC
            LIMIT ?
        """, (msg_data[7], msg_data[0], before))

        before_messages = []
        for msg in cursor.fetchall():
            before_messages.append(Message(
                timestamp=datetime.fromisoformat(msg[0]),
                sender=msg[1],
                chat_name=msg[2],
                content=msg[3],
                is_from_me=msg[4],
                chat_jid=msg[5],
                id=msg[6],
                media_type=msg[7], edited=msg[8], deleted=msg[9]
            ))

        cursor.execute("""
            SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.media_type, messages.edited_at IS NOT NULL, messages.deleted_at IS NOT NULL
            FROM messages
            JOIN chats ON messages.chat_jid = chats.jid
            WHERE messages.chat_jid = ? AND messages.timestamp > ?
            ORDER BY messages.timestamp ASC
            LIMIT ?
        """, (msg_data[7], msg_data[0], after))

        after_messages = []
        for msg in cursor.fetchall():
            after_messages.append(Message(
                timestamp=datetime.fromisoformat(msg[0]),
                sender=msg[1],
                chat_name=msg[2],
                content=msg[3],
                is_from_me=msg[4],
                chat_jid=msg[5],
                id=msg[6],
                media_type=msg[7], edited=msg[8], deleted=msg[9]
            ))

        return MessageContext(
            message=target_message,
            before=before_messages,
            after=after_messages
        )

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        raise
    finally:
        if conn:
            conn.close()


def list_chats(
    query: Optional[str] = None,
    limit: int = 20,
    page: int = 0,
    include_last_message: bool = True,
    sort_by: str = "last_active"
) -> List[Chat]:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        query_parts = ["""
            SELECT
                chats.jid,
                chats.name,
                chats.last_message_time,
                messages.content as last_message,
                messages.sender as last_sender,
                messages.is_from_me as last_is_from_me
            FROM chats
        """]

        if include_last_message:
            query_parts.append("""
                LEFT JOIN messages ON chats.jid = messages.chat_jid
                AND chats.last_message_time = messages.timestamp
            """)
        else:
            # The SELECT still names the messages columns: a join that matches nothing leaves them NULL.
            query_parts.append("LEFT JOIN messages ON 0")

        where_clauses = []
        params = []

        if query:
            where_clauses.append("(LOWER(chats.name) LIKE LOWER(?) OR chats.jid LIKE ?)")
            params.extend([f"%{query}%", f"%{query}%"])

        if where_clauses:
            query_parts.append("WHERE " + " AND ".join(where_clauses))

        order_by = "chats.last_message_time DESC" if sort_by == "last_active" else "chats.name"
        query_parts.append(f"ORDER BY {order_by}")

        offset = (page ) * limit
        query_parts.append("LIMIT ? OFFSET ?")
        params.extend([limit, offset])

        cursor.execute(" ".join(query_parts), tuple(params))
        chats = cursor.fetchall()

        result = []
        for chat_data in chats:
            chat = Chat(
                jid=chat_data[0],
                name=chat_data[1],
                last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
                last_message=chat_data[3],
                last_sender=chat_data[4],
                last_is_from_me=chat_data[5]
            )
            result.append(chat)

        return result

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if conn:
            conn.close()


def get_contact_chats(jid: str, limit: int = 20, page: int = 0) -> List[Chat]:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        cursor.execute("""
            SELECT
                c.jid,
                c.name,
                c.last_message_time,
                m.content as last_message,
                m.sender as last_sender,
                m.is_from_me as last_is_from_me
            FROM chats c
            LEFT JOIN messages m ON c.jid = m.chat_jid AND c.last_message_time = m.timestamp
            WHERE c.jid IN (SELECT chat_jid FROM messages WHERE sender = ? OR chat_jid = ?)
            ORDER BY c.last_message_time DESC
            LIMIT ? OFFSET ?
        """, (jid, jid, limit, page * limit))

        chats = cursor.fetchall()

        result = []
        for chat_data in chats:
            chat = Chat(
                jid=chat_data[0],
                name=chat_data[1],
                last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
                last_message=chat_data[3],
                last_sender=chat_data[4],
                last_is_from_me=chat_data[5]
            )
            result.append(chat)

        return result

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if conn:
            conn.close()


def get_last_interaction(jid: str) -> Optional[str]:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        cursor.execute("""
            SELECT
                m.timestamp,
                m.sender,
                c.name,
                m.content,
                m.is_from_me,
                c.jid,
                m.id,
                m.media_type, m.edited_at IS NOT NULL, m.deleted_at IS NOT NULL
            FROM messages m
            JOIN chats c ON m.chat_jid = c.jid
            WHERE m.sender = ? OR c.jid = ?
            ORDER BY m.timestamp DESC
            LIMIT 1
        """, (jid, jid))

        msg_data = cursor.fetchone()

        if not msg_data:
            return None

        message = Message(
            timestamp=datetime.fromisoformat(msg_data[0]),
            sender=msg_data[1],
            chat_name=msg_data[2],
            content=msg_data[3],
            is_from_me=msg_data[4],
            chat_jid=msg_data[5],
            id=msg_data[6],
            media_type=msg_data[7], edited=msg_data[8], deleted=msg_data[9]
        )

        return format_message(message)

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return None
    finally:
        if conn:
            conn.close()


def get_chat(chat_jid: str, include_last_message: bool = True) -> Optional[Chat]:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        query = """
            SELECT
                c.jid,
                c.name,
                c.last_message_time,
                m.content as last_message,
                m.sender as last_sender,
                m.is_from_me as last_is_from_me
            FROM chats c
        """

        if include_last_message:
            query += """
                LEFT JOIN messages m ON c.jid = m.chat_jid
                AND c.last_message_time = m.timestamp
            """
        else:
            # The SELECT still names the m columns: a join that matches nothing leaves them NULL.
            query += " LEFT JOIN messages m ON 0"

        query += " WHERE c.jid = ?"

        cursor.execute(query, (chat_jid,))
        chat_data = cursor.fetchone()

        if not chat_data:
            return None

        return Chat(
            jid=chat_data[0],
            name=chat_data[1],
            last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
            last_message=chat_data[3],
            last_sender=chat_data[4],
            last_is_from_me=chat_data[5]
        )

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return None
    finally:
        if conn:
            conn.close()


def get_direct_chat_by_contact(sender_phone_number: str) -> Optional[Chat]:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        cursor.execute("""
            SELECT
                c.jid,
                c.name,
                c.last_message_time,
                m.content as last_message,
                m.sender as last_sender,
                m.is_from_me as last_is_from_me
            FROM chats c
            LEFT JOIN messages m ON c.jid = m.chat_jid
                AND c.last_message_time = m.timestamp
            WHERE c.jid LIKE ? AND c.jid NOT LIKE '%@g.us'
            LIMIT 1
        """, (f"%{sender_phone_number}%",))

        chat_data = cursor.fetchone()

        if not chat_data:
            return None

        return Chat(
            jid=chat_data[0],
            name=chat_data[1],
            last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
            last_message=chat_data[3],
            last_sender=chat_data[4],
            last_is_from_me=chat_data[5]
        )

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return None
    finally:
        if conn:
            conn.close()


def list_unread_chats(limit: int = 20) -> List[Dict[str, Any]]:
    """Chats with messages received after the owner's last read (read receipt from the phone)
    or the last message the owner sent in the chat, whichever is later."""
    # History from before installation starts out read: the bridge fills last_read when it creates the column.
    conn = None
    try:
        conn = sqlite3.connect(f"file:{MESSAGES_DB_PATH}?mode=ro", uri=True)
        rows = conn.execute("""
            SELECT m.chat_jid, c.name, COUNT(*) AS unread, MAX(m.timestamp) AS last
            FROM messages m JOIN chats c ON c.jid = m.chat_jid
            WHERE m.is_from_me = 0
              AND m.timestamp > COALESCE(MAX(
                    COALESCE(c.last_read, ''),
                    COALESCE((SELECT MAX(timestamp) FROM messages WHERE chat_jid = m.chat_jid AND is_from_me = 1), '')
                  ), '')
            GROUP BY m.chat_jid
            ORDER BY last DESC
            LIMIT ?
        """, (limit,)).fetchall()
        return [{"jid": jid, "name": contact_name(jid) or name, "unread_count": n, "last_message_time": last}
                for jid, name, n, last in rows]
    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if conn:
            conn.close()


def _timestamp_text(moment: datetime) -> str:
    # Same format the bridge stores (local time with offset), otherwise the text comparison is wrong.
    return moment.astimezone().isoformat(sep=' ', timespec='seconds')


def start_cursor() -> str:
    """Opaque cursor "<rowid>|<since>" that skips everything already in the database."""
    conn = None
    try:
        conn = sqlite3.connect(f"file:{MESSAGES_DB_PATH}?mode=ro", uri=True)
        last_rowid = conn.execute("SELECT COALESCE(MAX(rowid), 0) FROM messages").fetchone()[0]
    except sqlite3.Error:
        last_rowid = 0
    finally:
        if conn:
            conn.close()
    # 10 minutes back so a message sent just before the cursor but delivered after it is not lost.
    return f"{last_rowid}|{_timestamp_text(datetime.now() - timedelta(minutes=10))}"


def fetch_new_messages(chat_jids: Optional[List[str]], cursor: str) -> Tuple[List[Message], str]:
    """Incoming messages after the cursor, optionally limited to chats (a person's phone/@lid pair counts as one)."""
    try:
        rowid_text, since = cursor.split('|', 1)
        last_rowid = int(rowid_text)
    except ValueError:
        raise ValueError(f"Invalid cursor: {cursor}")

    conn = None
    try:
        conn = sqlite3.connect(f"file:{MESSAGES_DB_PATH}?mode=ro", uri=True)
        sql = ("SELECT messages.rowid, messages.timestamp, messages.sender, messages.content, messages.chat_jid, "
               "messages.id, messages.media_type, chats.name, messages.edited_at IS NOT NULL, messages.deleted_at IS NOT NULL "
               "FROM messages LEFT JOIN chats ON messages.chat_jid = chats.jid "
               "WHERE messages.rowid > ? AND messages.timestamp >= ? AND messages.is_from_me = 0 "
               "AND messages.deleted_at IS NULL")
        params: List[Any] = [last_rowid, since]
        if chat_jids is not None:
            wanted = expand_jids(chat_jids)
            sql += f" AND messages.chat_jid IN ({','.join('?' * len(wanted))})"
            params += wanted
        rows = conn.execute(sql + " ORDER BY messages.rowid", params).fetchall()
    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return [], cursor
    finally:
        if conn:
            conn.close()

    found = []
    for rowid, timestamp, sender, content, chat_jid, message_id, media_type, chat_name, edited, deleted in rows:
        number = chat_jid.split('@')[0]
        if not chat_name or chat_name.isdigit() or chat_name == number:
            chat_name = contact_name(chat_jid) or chat_jid
        found.append(Message(
            timestamp=datetime.fromisoformat(timestamp), sender=sender, content=content, is_from_me=False,
            chat_jid=chat_jid, id=message_id, chat_name=chat_name, media_type=media_type, edited=edited,
            deleted=deleted, sender_name=contact_name(f"{sender}@lid") or contact_name(f"{sender}@s.whatsapp.net"),
        ))
        last_rowid = max(last_rowid, rowid)
    return found, f"{last_rowid}|{since}"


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
        if found:
            break
        if clock() >= deadline:
            break
        sleep(poll_interval)
    return {
        "messages": [{**asdict(m), "timestamp": m.timestamp.isoformat(sep=' ')} for m in found],
        "cursor": cursor,
        "timed_out": not found,
    }
