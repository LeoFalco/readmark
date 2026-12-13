"""Text the tools return for messages: date, chat, sender and content."""
from typing import List

from models import Message


def format_message(message: Message) -> str:
    """Format a single message as one line of text."""
    output = f"[{message.timestamp:%Y-%m-%d %H:%M:%S}] "
    if message.chat_name:
        output += f"Chat: {message.chat_name} "

    content_prefix = ""
    if message.media_type:
        content_prefix = f"[{message.media_type} - Message ID: {message.id} - Chat JID: {message.chat_jid}] "

    sender = "Me" if message.is_from_me else message.sender_name or message.sender
    status = "[deleted] " if message.deleted else "[edited] " if message.edited else ""
    return output + f"From: {sender}: {status}{content_prefix}{message.content}\n"


def format_messages_list(messages: List[Message]) -> str:
    if not messages:
        return "No messages to display."
    return "".join(format_message(message) for message in messages)
