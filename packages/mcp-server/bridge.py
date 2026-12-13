"""HTTP calls to the bridge: everything that needs WhatsApp connected."""
from typing import Any, Dict, List, Literal, Optional

import requests

import config

# Longer than requestDeadline in the bridge's server.go, so the bridge always answers before this gives up.
TIMEOUT = 200

def auth_headers() -> Dict[str, str]:
    """Token the bridge creates in store/api_token on its first start."""
    try:
        with open(config.TOKEN_PATH) as f:
            return {"Authorization": f"Bearer {f.read().strip()}"}
    except OSError:
        return {}


def _post(path: str, payload: Dict[str, Any]) -> Dict[str, Any]:
    """POST to the bridge with the token; the answer is {"success": bool, "message": str}."""
    try:
        response = requests.post(f"{config.WHATSAPP_API_BASE_URL}/{path}", json=payload, headers=auth_headers(),
                                 timeout=TIMEOUT)
    except requests.ConnectionError:
        return {"success": False, "message": config.BRIDGE_DOWN}
    except requests.RequestException as e:
        return {"success": False, "message": f"Request error: {e}"}
    if response.headers.get("Content-Type", "").startswith("application/json"):
        result = response.json()
        return {"success": result.get("success", False), "message": result.get("message", "Unknown response")}
    return {"success": False, "message": f"Error: HTTP {response.status_code} - {response.text.strip()}"}


def write_refused() -> Optional[Dict[str, Any]]:
    """The answer to anything that would send on WhatsApp in read-only mode, or None when writes are allowed."""
    return {"success": False, "message": config.READ_ONLY_MSG} if config.READ_ONLY else None


def _write(path: str, payload: Dict[str, Any]) -> Dict[str, Any]:
    return write_refused() or _post(path, payload)


def send_message(
    recipient: str,
    message: str,
    reply_to: Optional[str] = None,
    mentions: Optional[List[str]] = None
) -> Dict[str, Any]:
    """Send a WhatsApp message to a person or group. For group chats use the JID.

    Args:
        recipient: The recipient - either a phone number with country code but no + or other symbols,
                 or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
        message: The message text to send
        reply_to: Optional message ID (from list_messages) to reply quoting it
        mentions: Optional phone numbers or JIDs to mention; the text must contain "@<number>" for each
    """
    payload: Dict[str, Any] = {"recipient": recipient, "message": message}
    if reply_to:
        payload["reply_to"] = reply_to
    if mentions:
        payload["mentions"] = mentions
    return _write("send", payload)


def send_file(recipient: str, media_path: str) -> Dict[str, Any]:
    """Send a file such as a picture, raw audio, video or document via WhatsApp to the specified recipient. For group messages use the JID.

    Args:
        recipient: The recipient - either a phone number with country code but no + or other symbols,
                 or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
        media_path: The absolute path to the media file to send (image, video, document)
    """
    return _write("send", {"recipient": recipient, "media_path": media_path})


def download_media(message_id: str, chat_jid: str) -> Dict[str, Any]:
    """Download media from a WhatsApp message and get the local file path.

    Args:
        message_id: The ID of the message containing the media
        chat_jid: The JID of the chat containing the message

    Returns:
        A dictionary containing success status, a status message, and the file path if successful
    """
    result = _post("download", {"message_id": message_id, "chat_jid": chat_jid})
    if not result["success"]:
        return {"success": False, "message": f"Failed to download media: {result['message']}"}
    return {"success": True, "message": "Media downloaded successfully", "file_path": result["message"]}


def mark_chat_read(chat_jid: str) -> Dict[str, Any]:
    """Mark the unread incoming messages of a chat as read. Senders will see the blue ticks.

    Args:
        chat_jid: The JID of the chat (from list_unread_chats or list_chats)
    """
    return _write("mark_read", {"chat_jid": chat_jid})


def send_reaction(chat_jid: str, message_id: str, emoji: str) -> Dict[str, Any]:
    """React to a message with an emoji. An empty emoji removes the reaction.

    Args:
        chat_jid: The JID of the chat the message is in
        message_id: The message ID (from list_messages)
        emoji: A single emoji, e.g. "👍", or "" to remove
    """
    return _write("react", {"chat_jid": chat_jid, "message_id": message_id, "emoji": emoji})


def edit_message(chat_jid: str, message_id: str, message: str) -> Dict[str, Any]:
    """Replace the text of a text message you sent, up to 15 minutes after sending it.

    Args:
        chat_jid: The JID of the chat the message is in
        message_id: The message ID (returned by send_message)
        message: The new text
    """
    return _write("edit", {"chat_jid": chat_jid, "message_id": message_id, "message": message})


def delete_message(chat_jid: str, message_id: str) -> Dict[str, Any]:
    """Delete a message you sent for everyone in the chat, up to 60 hours after sending it. It cannot be undone.

    Args:
        chat_jid: The JID of the chat the message is in
        message_id: The message ID (returned by send_message)
    """
    return _write("delete", {"chat_jid": chat_jid, "message_id": message_id})


def set_typing(chat_jid: str, state: Literal["typing", "recording", "paused"] = "typing") -> Dict[str, Any]:
    """Show "typing…" or "recording audio…" in a chat while working out a reply, or stop it.
    WhatsApp hides the indicator by itself after a while, or when a message is sent; call again to keep it.
    Always finish with state "paused": until then the account shows as online and the phone gets no notifications.

    Args:
        chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
        state: "typing", "recording" (audio) or "paused" to stop
    """
    return _write("typing", {"chat_jid": chat_jid, "state": state})


def get_last_seen(recipient: str) -> Dict[str, Any]:
    """Tell whether a contact is online now and, if not, when they were last seen.
    The contact's privacy settings (or yours) may hide the last seen; then the answer says so.
    Takes a few seconds, and shows your account as online for that time.

    Args:
        recipient: Phone number with country code (no + or symbols) or the contact JID
    """
    return _post("last_seen", {"recipient": recipient})


def forward_message(chat_jid: str, message_id: str, recipient: str) -> Dict[str, Any]:
    """Forward a text, image, video, audio or document message to another chat, shown with WhatsApp's "Forwarded" label.

    Args:
        chat_jid: The JID of the chat the message is in
        message_id: The message ID (from list_messages)
        recipient: A phone number with country code but no + or other symbols, or a JID (group JIDs end with @g.us)
    """
    return _write("forward", {"chat_jid": chat_jid, "message_id": message_id, "recipient": recipient})


def add_group_participants(group_jid: str, participants: List[str]) -> Dict[str, Any]:
    """Add people to a WhatsApp group. Requires being an admin of the group.

    Args:
        group_jid: The group JID (ends with @g.us, from list_chats)
        participants: Phone numbers with country code (no + or symbols) or contact JIDs
    """
    return _write("group_add", {"group_jid": group_jid, "participants": participants})


def send_poll(chat_jid: str, question: str, options: List[str], selectable_count: int = 1) -> Dict[str, Any]:
    """Send a native WhatsApp poll to a chat or group.

    Args:
        chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
        question: The poll question
        options: 2 to 12 answer options
        selectable_count: How many options each person may pick; 1 = single choice, 0 = any number
    """
    return _write("poll", {"chat_jid": chat_jid, "question": question, "options": options,
                           "selectable_count": selectable_count})


def get_poll_votes(chat_jid: str = "", poll_id: str = "") -> Dict[str, Any]:
    """Show who voted what in a poll sent with send_poll and, in groups, who has not voted yet.
    Only votes received while the bridge was running are known.

    Args:
        chat_jid: The chat JID; uses the latest poll sent there when poll_id is empty
        poll_id: The poll message ID returned by send_poll
    """
    return _post("poll_votes", {"chat_jid": chat_jid, "poll_id": poll_id})


def get_group_participants(group_jid: str) -> Dict[str, Any]:
    """List the members of a WhatsApp group: count, then one "name (number)" per line.

    Args:
        group_jid: The group JID (ends with @g.us, from list_chats)
    """
    return _post("group_info", {"group_jid": group_jid})


def check_whatsapp_numbers(phones: List[str]) -> Dict[str, Any]:
    """Check whether phone numbers are on WhatsApp, one line per number.

    A registered number comes with the JID WhatsApp resolved for it, which can differ from the number
    given (for example a Brazilian mobile with or without the ninth digit); send to that JID. Business
    accounts also show their verified name.

    Args:
        phones: Phone numbers with the country code, e.g. ["5511999990000"]
    """
    return _post("check_numbers", {"phones": phones})


def request_chat_history(chat_jid: str, count: int = 50) -> Dict[str, Any]:
    """Ask the phone for messages older than the oldest one stored for a chat, then read them with list_messages.
    The phone must be online. Waits up to 45 s for the answer and reports how many older messages were stored.
    Call again to go further back.

    Args:
        chat_jid: The JID of the chat (from list_chats); the chat needs at least one stored message
        count: How many older messages to ask for (default 50)
    """
    return _post("request_history", {"chat_jid": chat_jid, "count": count})
