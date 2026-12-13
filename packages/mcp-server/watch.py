import argparse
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
        try:
            found, cursor = fetch_new_messages(args.chat, cursor)
        except Exception as e:
            # stdout carries only messages; a failed poll is retried on the next one.
            print(f"Watch error: {e}", file=sys.stderr)
            found = []
        for message in found:
            print(json.dumps(message.to_json()), flush=True)
        sleep(args.interval)


if __name__ == "__main__":
    main()
