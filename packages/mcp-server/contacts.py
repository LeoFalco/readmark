"""Contacts and names: the chats table and the address book that the WhatsApp session syncs."""
from typing import List, Optional

import db
from models import Contact

_CONTACT_NAME = "COALESCE(NULLIF(c.full_name, ''), NULLIF(c.push_name, ''), NULLIF(c.business_name, ''))"


def _counterparts(jid: str) -> List[str]:
    """The other JID of the same person: the phone JID of an @lid, and the reverse."""
    user, _, server = jid.partition('@')
    if server == 'lid':
        return [f"{pn}@s.whatsapp.net" for (pn,) in db.session("SELECT pn FROM whatsmeow_lid_map WHERE lid = ?", (user,))]
    if server == 's.whatsapp.net':
        return [f"{lid}@lid" for (lid,) in db.session("SELECT lid FROM whatsmeow_lid_map WHERE pn = ?", (user,))]
    return []


def contact_name(jid: str) -> Optional[str]:
    """Name in the synced address book for a person JID, resolving the @lid through the phone number."""
    if jid.endswith('@lid'):
        phones = _counterparts(jid)
        if not phones:
            return None
        jid = phones[0]
    elif not jid.endswith('@s.whatsapp.net'):
        return None
    rows = db.session(f"SELECT {_CONTACT_NAME} FROM whatsmeow_contacts c WHERE c.their_jid = ?", (jid,))
    return rows[0][0] if rows else None


def sender_name(sender: str) -> str:
    """Name for a message sender, which the bridge stores without the "@..." (number or LID)."""
    for jid in (f"{sender}@lid", f"{sender}@s.whatsapp.net"):
        name = contact_name(jid)
        if name:
            return name
    rows = db.messages("""
        SELECT name FROM chats
        WHERE jid IN (?, ?) AND name IS NOT NULL AND name != ''
        LIMIT 1
    """, (f"{sender}@s.whatsapp.net", f"{sender}@lid"))
    return rows[0][0] if rows else sender


def chat_name(jid: str, stored: Optional[str]) -> str:
    """The stored chat name, unless the bridge only had the number for it; then the address book name or the JID."""
    if stored and not stored.isdigit() and stored != jid.partition('@')[0]:
        return stored
    return contact_name(jid) or stored or jid


def search_contacts(query: str) -> List[Contact]:
    """Search WhatsApp contacts by name or phone number.

    Args:
        query: Search term to match against contact names or phone numbers
    """
    pattern = f"%{query}%"
    rows = db.messages("""
        SELECT DISTINCT jid, name
        FROM chats
        WHERE (LOWER(name) LIKE LOWER(?) OR LOWER(jid) LIKE LOWER(?))
          AND jid NOT LIKE '%@g.us'
        ORDER BY name, jid
        LIMIT 50
    """, (pattern, pattern))
    result = [Contact(phone_number=jid.split('@')[0], name=name, jid=jid) for jid, name in rows]

    # A chat stored under its @lid has no name in `chats`: also search the synced address book.
    seen = {c.jid for c in result}
    for contact in search_address_book(query):
        if contact.jid not in seen:
            seen.add(contact.jid)
            result.append(contact)
    return result


def search_address_book(query: str) -> List[Contact]:
    """Address book contacts synced by the WhatsApp session, with the @lid when the chat uses it."""
    pattern = f"%{query}%"
    rows = db.session(f"""
        SELECT c.their_jid, {_CONTACT_NAME}, m.lid
        FROM whatsmeow_contacts c
        LEFT JOIN whatsmeow_lid_map m ON m.pn = substr(c.their_jid, 1, instr(c.their_jid, '@') - 1)
        WHERE c.their_jid LIKE '%@s.whatsapp.net'
          AND (c.full_name LIKE ? OR c.push_name LIKE ? OR c.business_name LIKE ? OR c.their_jid LIKE ?)
        LIMIT 50
    """, (pattern, pattern, pattern, pattern))
    return [
        Contact(phone_number=jid.split('@')[0], name=name, jid=f"{lid}@lid" if lid else jid)
        for jid, name, lid in rows
    ]


def expand_jids(jids: List[str]) -> List[str]:
    """Each person JID with its counterpart (phone JID <-> @lid); groups pass as they are."""
    result: List[str] = []
    for jid in jids:
        for candidate in [jid] + _counterparts(jid):
            if candidate not in result:
                result.append(candidate)
    return result
