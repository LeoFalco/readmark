"""Claude Code channel: pushes new incoming messages of the watched chats to the session as channel events."""
import asyncio
import sys
from typing import Any, Dict, List, Optional

from mcp.server.fastmcp import Context
from mcp.shared.message import SessionMessage
from mcp.types import JSONRPCMessage, JSONRPCNotification

from messages import fetch_new_messages, start_cursor
from models import Message


def channel_notification(message: Message) -> SessionMessage:
    meta = {
        "chat_jid": message.chat_jid,
        "chat_name": message.chat_name or "",
        "sender": message.sender,
        "sender_name": message.sender_name or "",
        "message_id": message.id,
        "timestamp": message.timestamp.isoformat(),
    }
    content = message.content or f"[{message.media_type}]"
    return SessionMessage(message=JSONRPCMessage(JSONRPCNotification(
        jsonrpc="2.0", method="notifications/claude/channel", params={"content": content, "meta": meta})))


class ChannelWatcher:
    def __init__(self) -> None:
        self.chat_jids: List[str] = []
        self._task: Optional["asyncio.Task[None]"] = None

    async def watch(self, session: Any, chat_jids: List[str], interval: float = 1.0) -> None:
        """Start following these chats, replacing any earlier watch."""
        self.unwatch()
        self.chat_jids = list(chat_jids)
        self._task = asyncio.create_task(self._run(session, self.chat_jids, start_cursor(), interval))

    def unwatch(self) -> None:
        if self._task:
            self._task.cancel()
            self._task = None
        self.chat_jids = []

    async def _run(self, session: Any, chat_jids: List[str], cursor: str, interval: float) -> None:
        while True:
            try:
                found, cursor = fetch_new_messages(chat_jids, cursor)
            except Exception as e:
                print(f"Channel watcher error: {e}", file=sys.stderr)
                found = []
            for message in found:
                try:
                    await session.send_message(channel_notification(message))
                except Exception as e:
                    print(f"Channel watcher could not deliver {message.id}: {e}", file=sys.stderr)
            await asyncio.sleep(interval)


watcher = ChannelWatcher()


async def watch_chats(chat_jids: List[str], ctx: Context) -> Dict[str, Any]:
    """Follow these chats: each new incoming message reaches Claude Code as a channel event. Replaces any earlier watch.

    Args:
        chat_jids: The JIDs of the chats to follow (from list_chats)
    """
    if not chat_jids:
        return {"success": False, "message": "chat_jids must not be empty"}
    await watcher.watch(ctx.session, chat_jids)
    return {"success": True, "watching": chat_jids,
            "note": "Events only reach Claude Code started with --dangerously-load-development-channels server:whatsapp; otherwise run watch.py in the background or use wait_for_messages."}


def unwatch_chats() -> Dict[str, Any]:
    """Stop following the chats set with watch_chats."""
    watcher.unwatch()
    return {"success": True}
