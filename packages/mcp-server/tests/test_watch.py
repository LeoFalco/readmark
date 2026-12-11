import json
import sqlite3
from datetime import datetime
from typing import Any, Callable, Dict, List, Optional, Tuple

import pytest

import watch
from conftest import ALICE, BOB


class StopLoop(Exception):
    pass


def insert_incoming(db_path: str, chat_jid: str, content: str) -> None:
    conn = sqlite3.connect(db_path)
    conn.execute(
        "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me, media_type) VALUES (?, ?, ?, ?, ?, 0, NULL)",
        (f"{chat_jid}-{content}", chat_jid, "5511999990001", content, datetime.now().astimezone().isoformat(sep=" ", timespec="seconds")),
    )
    conn.commit()
    conn.close()


def run_watch(argv: List[str], db_path: str, inserts: List[Tuple[str, str]], capsys: pytest.CaptureFixture) -> Tuple[str, str, List[float]]:
    # The first sleep inserts the messages, the second stops the loop: one poll sees them.
    sleeps: List[float] = []

    def fake_sleep(seconds: float) -> None:
        sleeps.append(seconds)
        if len(sleeps) == 1:
            for chat_jid, content in inserts:
                insert_incoming(db_path, chat_jid, content)
        else:
            raise StopLoop()

    with pytest.raises(StopLoop):
        watch.main(argv, sleep=fake_sleep)
    captured = capsys.readouterr()
    return captured.out, captured.err, sleeps


def test_prints_one_json_line_per_message(messages_db: str, capsys: pytest.CaptureFixture) -> None:
    out, _, sleeps = run_watch(["--chat", ALICE], messages_db, [(ALICE, "ping")], capsys)

    lines = out.splitlines()
    assert len(lines) == 1
    line = json.loads(lines[0])
    assert (line["chat_jid"], line["content"]) == (ALICE, "ping")
    assert set(line) == {"id", "chat_jid", "chat_name", "sender", "sender_name", "timestamp", "content", "media_type"}
    assert line["media_type"] is None
    assert sleeps == [1.0, 1.0]


def test_without_chat_streams_every_chat(messages_db: str, capsys: pytest.CaptureFixture) -> None:
    out, _, _ = run_watch([], messages_db, [(ALICE, "one"), (BOB, "two")], capsys)

    assert [json.loads(line)["content"] for line in out.splitlines()] == ["one", "two"]


def test_chat_filter_drops_other_chats(messages_db: str, capsys: pytest.CaptureFixture) -> None:
    out, _, _ = run_watch(["--chat", ALICE], messages_db, [(BOB, "skip"), (ALICE, "keep")], capsys)

    assert [json.loads(line)["content"] for line in out.splitlines()] == ["keep"]


def test_interval_option_sets_the_sleep(messages_db: str, capsys: pytest.CaptureFixture) -> None:
    _, _, sleeps = run_watch(["--interval", "2.5"], messages_db, [], capsys)

    assert sleeps == [2.5, 2.5]


def test_database_error_goes_to_stderr_not_stdout(tmp_path, capsys: pytest.CaptureFixture) -> None:
    # Without a database, fetch_new_messages prints a "Database error" line; the JSON stream must stay clean.
    out, err, _ = run_watch([], str(tmp_path / "missing.db"), [], capsys)

    assert out == ""
    assert "Database error" in err
