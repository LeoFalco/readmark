import argparse
import contextlib
import json
import sys
import time
from typing import Callable, List, Optional

from messages import fetch_new_messages, start_cursor


def main(argv: Optional[List[str]] = None, sleep: Callable[[float], None] = time.sleep) -> None:
    parser = argparse.ArgumentParser(description="Print new incoming WhatsApp messages as JSON lines.")
    parser.add_argument("--chat", action="append", help="chat JID to watch; repeat for several, omit for all chats")
    parser.add_argument("--interval", type=float, default=1.0, help="seconds between database polls")
    args = parser.parse_args(argv)

    cursor = start_cursor()
    while True:
        # fetch_new_messages reports database errors with print(); send them to stderr so stdout stays JSON only.
        with contextlib.redirect_stdout(sys.stderr):
            found, cursor = fetch_new_messages(args.chat, cursor)
        for message in found:
            print(json.dumps({
                "id": message.id,
                "chat_jid": message.chat_jid,
                "chat_name": message.chat_name,
                "sender": message.sender,
                "sender_name": message.sender_name,
                "timestamp": message.timestamp.isoformat(),
                "content": message.content,
                "media_type": message.media_type,
            }), flush=True)
        sleep(args.interval)


if __name__ == "__main__":
    main()
