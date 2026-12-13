"""Read-only queries on the bridge's SQLite files, which the bridge keeps writing to."""
import sqlite3
from contextlib import closing
from datetime import datetime
from typing import Any, List, Sequence

import config


def _query(path: str, sql: str, params: Sequence[Any]) -> List[Any]:
    with closing(sqlite3.connect(f"file:{path}?mode=ro", uri=True)) as conn:
        conn.row_factory = sqlite3.Row
        return conn.execute(sql, params).fetchall()


def messages(sql: str, params: Sequence[Any] = ()) -> List[Any]:
    return _query(config.MESSAGES_DB_PATH, sql, params)


def session(sql: str, params: Sequence[Any] = ()) -> List[Any]:
    """Rows from the whatsmeow session database, or none when it is missing or its schema changed:
    it only adds names, so the JIDs are shown instead."""
    try:
        return _query(config.SESSION_DB_PATH, sql, params)
    except sqlite3.Error:
        return []


def stored_time(moment: datetime) -> str:
    """The text form the bridge stores times in (local time with offset); SQL compares times as text."""
    return moment.astimezone().isoformat(sep=' ', timespec='seconds')
