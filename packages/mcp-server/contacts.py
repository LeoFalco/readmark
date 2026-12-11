"""Contacts and names: the chats table and the address book that the WhatsApp session syncs."""
import sqlite3
from typing import List, Optional

from config import MESSAGES_DB_PATH, SESSION_DB_PATH
from models import Contact


def get_sender_name(sender_jid: str) -> str:
    # The bridge stores only the user part (number or LID), without the "@...".
    if '@' in sender_jid:
        jids = [sender_jid]
    else:
        jids = [f"{sender_jid}@lid", f"{sender_jid}@s.whatsapp.net"]
    for jid in jids:
        name = contact_name(jid)
        if name:
            return name
    conn = None
    try:
        conn = sqlite3.connect(f"file:{MESSAGES_DB_PATH}?mode=ro", uri=True)
        user = sender_jid.split('@')[0]
        row = conn.execute("""
            SELECT name FROM chats
            WHERE jid IN (?, ?) AND name IS NOT NULL AND name != ''
            LIMIT 1
        """, (f"{user}@s.whatsapp.net", f"{user}@lid")).fetchone()
        return row[0] if row else sender_jid
    except sqlite3.Error as e:
        print(f"Database error while getting sender name: {e}")
        return sender_jid
    finally:
        if conn:
            conn.close()


def search_contacts(query: str) -> List[Contact]:
    conn = None
    try:
        conn = sqlite3.connect(MESSAGES_DB_PATH)
        cursor = conn.cursor()

        search_pattern = '%' +query + '%'

        cursor.execute("""
            SELECT DISTINCT
                jid,
                name
            FROM chats
            WHERE
                (LOWER(name) LIKE LOWER(?) OR LOWER(jid) LIKE LOWER(?))
                AND jid NOT LIKE '%@g.us'
            ORDER BY name, jid
            LIMIT 50
        """, (search_pattern, search_pattern))

        contacts = cursor.fetchall()

        result = []
        for contact_data in contacts:
            contact = Contact(
                phone_number=contact_data[0].split('@')[0],
                name=contact_data[1],
                jid=contact_data[0]
            )
            result.append(contact)

        # A chat stored under its @lid has no name in `chats`: also search the synced address book.
        seen = {c.jid for c in result}
        for contact in search_address_book(query):
            if contact.jid not in seen:
                seen.add(contact.jid)
                result.append(contact)

        return result

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if conn:
            conn.close()


def search_address_book(query: str) -> List[Contact]:
    """Address book contacts synced by the WhatsApp session, with the @lid when the chat uses it."""
    conn = None
    try:
        conn = sqlite3.connect(f"file:{SESSION_DB_PATH}?mode=ro", uri=True)
        pattern = f"%{query}%"
        rows = conn.execute("""
            SELECT c.their_jid,
                   COALESCE(NULLIF(c.full_name, ''), NULLIF(c.push_name, ''), NULLIF(c.business_name, '')),
                   m.lid
            FROM whatsmeow_contacts c
            LEFT JOIN whatsmeow_lid_map m ON m.pn = substr(c.their_jid, 1, instr(c.their_jid, '@') - 1)
            WHERE c.their_jid LIKE '%@s.whatsapp.net'
              AND (c.full_name LIKE ? OR c.push_name LIKE ? OR c.business_name LIKE ? OR c.their_jid LIKE ?)
            LIMIT 50
        """, (pattern, pattern, pattern, pattern)).fetchall()
        return [
            Contact(phone_number=jid.split('@')[0], name=name, jid=f"{lid}@lid" if lid else jid)
            for jid, name, lid in rows
        ]
    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if conn:
            conn.close()


def contact_name(jid: str) -> Optional[str]:
    """Name in the synced address book for a person JID, resolving the @lid through the phone number."""
    user, _, server = jid.partition('@')
    if server not in ('lid', 's.whatsapp.net'):
        return None
    conn = None
    try:
        conn = sqlite3.connect(f"file:{SESSION_DB_PATH}?mode=ro", uri=True)
        if server == 'lid':
            row = conn.execute("SELECT pn FROM whatsmeow_lid_map WHERE lid = ?", (user,)).fetchone()
            if not row:
                return None
            user = row[0]
        row = conn.execute("""
            SELECT COALESCE(NULLIF(full_name, ''), NULLIF(push_name, ''), NULLIF(business_name, ''))
            FROM whatsmeow_contacts WHERE their_jid = ?
        """, (f"{user}@s.whatsapp.net",)).fetchone()
        return row[0] if row else None
    except sqlite3.Error:
        return None
    finally:
        if conn:
            conn.close()


def expand_jids(jids: List[str]) -> List[str]:
    """Each person JID with its counterpart (phone JID <-> @lid); groups pass as they are."""
    conn = None
    try:
        conn = sqlite3.connect(f"file:{SESSION_DB_PATH}?mode=ro", uri=True)
        result: List[str] = []
        for jid in jids:
            user, _, server = jid.partition('@')
            candidates = [jid]
            if server == 'lid':
                candidates += [f"{pn}@s.whatsapp.net" for (pn,) in
                               conn.execute("SELECT pn FROM whatsmeow_lid_map WHERE lid = ?", (user,))]
            elif server == 's.whatsapp.net':
                candidates += [f"{lid}@lid" for (lid,) in
                               conn.execute("SELECT lid FROM whatsmeow_lid_map WHERE pn = ?", (user,))]
            for candidate in candidates:
                if candidate not in result:
                    result.append(candidate)
        return result
    except sqlite3.Error as e:
        print(f"Database error while expanding JIDs: {e}")
        return list(jids)
    finally:
        if conn:
            conn.close()
