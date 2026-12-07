"""Text the tools return for messages: date, chat, sender and content."""
from typing import List

from contacts import get_sender_name
from models import Message


def format_message(message: Message, show_chat_info: bool = True) -> str:
    """Format a single message as one line of text."""
    output = ""

    if show_chat_info and message.chat_name:
        output += f"[{message.timestamp:%Y-%m-%d %H:%M:%S}] Chat: {message.chat_name} "
    else:
        output += f"[{message.timestamp:%Y-%m-%d %H:%M:%S}] "

    content_prefix = ""
    if hasattr(message, 'media_type') and message.media_type:
        content_prefix = f"[{message.media_type} - Message ID: {message.id} - Chat JID: {message.chat_jid}] "

    sender_name = "Me"
    if not message.is_from_me:
        try:
            sender_name = get_sender_name(message.sender)
        except Exception as e:
            print(f"Error looking up sender name: {e}")
            sender_name = message.sender
    status = "[deleted] " if message.deleted else "[edited] " if message.edited else ""
    output += f"From: {sender_name}: {status}{content_prefix}{message.content}\n"
    return output


def format_messages_list(messages: List[Message], show_chat_info: bool = True) -> str:
    output = ""
    if not messages:
        output += "No messages to display."
        return output

    for message in messages:
        output += format_message(message, show_chat_info)
    return output

