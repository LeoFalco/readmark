"""HTTP calls to the bridge: everything that needs WhatsApp connected."""
import os.path
from typing import Any, Dict, List, Optional, Tuple

import requests

import audio
from config import BRIDGE_DOWN, READ_ONLY, READ_ONLY_MSG, TOKEN_PATH, WHATSAPP_API_BASE_URL


def auth_headers() -> Dict[str, str]:
    """Token the bridge creates in store/api_token on its first start."""
    try:
        with open(TOKEN_PATH) as f:
            return {"Authorization": f"Bearer {f.read().strip()}"}
    except OSError:
        return {}


def bridge_post(path: str, payload: Dict[str, Any], timeout: float = 30) -> Tuple[bool, str]:
    """POST to the bridge with the token, returning (success, message) like send_message."""
    try:
        response = requests.post(f"{WHATSAPP_API_BASE_URL}/{path}", json=payload, headers=auth_headers(), timeout=timeout)
        if response.headers.get("Content-Type", "").startswith("application/json"):
            result = response.json()
            return result.get("success", False), result.get("message", "Unknown response")
        return False, f"Error: HTTP {response.status_code} - {response.text.strip()}"
    except requests.ConnectionError:
        return False, BRIDGE_DOWN
    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"


def mark_chat_read(chat_jid: str) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("mark_read", {"chat_jid": chat_jid})


def send_reaction(chat_jid: str, message_id: str, emoji: str) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("react", {"chat_jid": chat_jid, "message_id": message_id, "emoji": emoji})


def edit_message(chat_jid: str, message_id: str, message: str) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("edit", {"chat_jid": chat_jid, "message_id": message_id, "message": message})


def delete_message(chat_jid: str, message_id: str) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("delete", {"chat_jid": chat_jid, "message_id": message_id})


def set_typing(chat_jid: str, state: str) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("typing", {"chat_jid": chat_jid, "state": state})


def get_last_seen(recipient: str) -> Tuple[bool, str]:
    return bridge_post("last_seen", {"recipient": recipient})


def forward_message(chat_jid: str, message_id: str, recipient: str) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    # Media is downloaded (maybe resent by the phone) and uploaded again before the bridge answers.
    return bridge_post("forward", {"chat_jid": chat_jid, "message_id": message_id, "recipient": recipient}, timeout=180)


def add_group_participants(group_jid: str, participants: List[str]) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("group_add", {"group_jid": group_jid, "participants": participants})


def send_poll(chat_jid: str, question: str, options: List[str], selectable_count: int = 1) -> Tuple[bool, str]:
    if READ_ONLY:
        return False, READ_ONLY_MSG
    return bridge_post("poll", {"chat_jid": chat_jid, "question": question, "options": options, "selectable_count": selectable_count})


def get_poll_votes(chat_jid: str = "", poll_id: str = "") -> Tuple[bool, str]:
    return bridge_post("poll_votes", {"chat_jid": chat_jid, "poll_id": poll_id})


def get_group_participants(group_jid: str) -> Tuple[bool, str]:
    return bridge_post("group_info", {"group_jid": group_jid})


def check_whatsapp_numbers(phones: List[str]) -> Tuple[bool, str]:
    return bridge_post("check_numbers", {"phones": phones})


# The bridge waits up to 45 s for the phone's answer (historyAnswerTimeout in history.go).
HISTORY_REQUEST_TIMEOUT = 60


def request_chat_history(chat_jid: str, count: int = 50) -> Tuple[bool, str]:
    return bridge_post("request_history", {"chat_jid": chat_jid, "count": count}, timeout=HISTORY_REQUEST_TIMEOUT)


def bridge_health() -> Tuple[bool, str]:
    """(ok, reason): the bridge responds and is connected to WhatsApp."""
    try:
        status = requests.get(f"{WHATSAPP_API_BASE_URL}/health", timeout=3).json()
    except requests.RequestException:
        return False, BRIDGE_DOWN
    if not status.get("logged_in"):
        return False, "Bridge is up, but the WhatsApp session was logged out: the QR code must be scanned again."
    if not status.get("connected"):
        return False, "Bridge is up, but not connected to WhatsApp right now (reconnecting)."
    return True, "ok"


def send_message(recipient: str, message: str, reply_to: Optional[str] = None,
                 mentions: Optional[List[str]] = None) -> Tuple[bool, str]:
    if not recipient:
        return False, "Recipient must be provided"
    if READ_ONLY:
        return False, READ_ONLY_MSG

    ok, reason = bridge_health()
    if not ok:
        return False, reason

    payload: Dict[str, Any] = {"recipient": recipient, "message": message}
    if reply_to:
        payload["reply_to"] = reply_to
    if mentions:
        payload["mentions"] = mentions
    return bridge_post("send", payload)


# The bridge only responds after it has uploaded the media to WhatsApp.
MEDIA_SEND_TIMEOUT = 120


def send_file(recipient: str, media_path: str) -> Tuple[bool, str]:
    if not recipient:
        return False, "Recipient must be provided"
    if READ_ONLY:
        return False, READ_ONLY_MSG
    if not media_path:
        return False, "Media path must be provided"
    if not os.path.isfile(media_path):
        return False, f"Media file not found: {media_path}"

    return bridge_post("send", {"recipient": recipient, "media_path": media_path}, timeout=MEDIA_SEND_TIMEOUT)


def send_audio_message(recipient: str, media_path: str) -> Tuple[bool, str]:
    if not recipient:
        return False, "Recipient must be provided"
    if READ_ONLY:
        return False, READ_ONLY_MSG
    if not media_path:
        return False, "Media path must be provided"
    if not os.path.isfile(media_path):
        return False, f"Media file not found: {media_path}"

    send_path = media_path
    if not media_path.endswith(".ogg"):
        try:
            send_path = audio.convert_to_opus_ogg_temp(media_path)
        except Exception as e:
            return False, f"Error converting file to opus ogg. You likely need to install ffmpeg: {str(e)}"

    try:
        return bridge_post("send", {"recipient": recipient, "media_path": send_path}, timeout=MEDIA_SEND_TIMEOUT)
    finally:
        if send_path != media_path:
            os.unlink(send_path)


def download_media(message_id: str, chat_jid: str) -> Optional[str]:
    """Download media from a message and return the local file path.

    Args:
        message_id: The ID of the message containing the media
        chat_jid: The JID of the chat containing the message

    Returns:
        The local file path if download was successful, None otherwise
    """
    try:
        url = f"{WHATSAPP_API_BASE_URL}/download"
        payload = {
            "message_id": message_id,
            "chat_jid": chat_jid
        }

        # Covers the first CDN attempt plus the resend from the phone, which the bridge waits up to 60 s for.
        response = requests.post(url, json=payload, headers=auth_headers(), timeout=180)

        if response.status_code == 200:
            result = response.json()
            if result.get("success", False):
                path = result.get("path")
                print(f"Media downloaded successfully: {path}")
                return path
            else:
                print(f"Download failed: {result.get('message', 'Unknown error')}")
                return None
        else:
            print(f"Error: HTTP {response.status_code} - {response.text}")
            return None

    except requests.RequestException as e:
        print(f"Request error: {str(e)}")
        return None
    except Exception as e:
        print(f"Unexpected error: {str(e)}")
        return None
