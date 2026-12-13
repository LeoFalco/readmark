from pathlib import Path
from typing import Any, Callable, Dict

import pytest
import requests

import bridge
import config
from config import BRIDGE_DOWN, READ_ONLY_MSG, WHATSAPP_API_BASE_URL
from conftest import FakeBridge, FakeResponse

DONE = {"success": True, "message": "done"}


def test_auth_headers_reads_token(tmp_path: Path) -> None:
    (tmp_path / "api_token").write_text("secret\n")
    assert bridge.auth_headers() == {"Authorization": "Bearer secret"}


def test_auth_headers_without_token() -> None:
    assert bridge.auth_headers() == {}


def test_post_sends_token_and_payload(tmp_path: Path, fake_bridge: FakeBridge) -> None:
    (tmp_path / "api_token").write_text("secret")
    assert bridge.mark_chat_read("c") == DONE
    assert fake_bridge.posts == [{
        "url": f"{WHATSAPP_API_BASE_URL}/mark_read",
        "json": {"chat_jid": "c"},
        "headers": {"Authorization": "Bearer secret"},
        "timeout": bridge.TIMEOUT,
    }]


@pytest.mark.parametrize("response, error, message", [
    (FakeResponse(body={}), None, "Unknown response"),
    (FakeResponse(status_code=401, text="unauthorized\n", content_type="text/plain"), None, "Error: HTTP 401 - unauthorized"),
    (FakeResponse(), requests.ConnectionError(), BRIDGE_DOWN),
    (FakeResponse(), requests.Timeout("too slow"), "Request error: too slow"),
])
def test_post_failures(fake_bridge: FakeBridge, response: FakeResponse, error: Exception, message: str) -> None:
    fake_bridge.response, fake_bridge.error = response, error
    assert bridge.get_last_seen("1") == {"success": False, "message": message}


@pytest.mark.parametrize("call, path, payload", [
    (lambda: bridge.mark_chat_read("c"), "mark_read", {"chat_jid": "c"}),
    (lambda: bridge.send_reaction("c", "m", "👍"), "react", {"chat_jid": "c", "message_id": "m", "emoji": "👍"}),
    (lambda: bridge.edit_message("c", "m", "new"), "edit", {"chat_jid": "c", "message_id": "m", "message": "new"}),
    (lambda: bridge.delete_message("c", "m"), "delete", {"chat_jid": "c", "message_id": "m"}),
    (lambda: bridge.forward_message("c", "m", "1"), "forward", {"chat_jid": "c", "message_id": "m", "recipient": "1"}),
    (lambda: bridge.add_group_participants("g", ["1"]), "group_add", {"group_jid": "g", "participants": ["1"]}),
    (lambda: bridge.send_poll("c", "Q?", ["a", "b"], 0), "poll",
     {"chat_jid": "c", "question": "Q?", "options": ["a", "b"], "selectable_count": 0}),
    (lambda: bridge.get_poll_votes("c", "p"), "poll_votes", {"chat_jid": "c", "poll_id": "p"}),
    (lambda: bridge.get_group_participants("g"), "group_info", {"group_jid": "g"}),
    (lambda: bridge.check_whatsapp_numbers(["5511"]), "check_numbers", {"phones": ["5511"]}),
    (lambda: bridge.request_chat_history("c"), "request_history", {"chat_jid": "c", "count": 50}),
    (lambda: bridge.set_typing("c"), "typing", {"chat_jid": "c", "state": "typing"}),
    (lambda: bridge.get_last_seen("1"), "last_seen", {"recipient": "1"}),
    (lambda: bridge.send_message("1", "hi"), "send", {"recipient": "1", "message": "hi"}),
    (lambda: bridge.send_message("1", "hi @2", reply_to="m1", mentions=["2"]), "send",
     {"recipient": "1", "message": "hi @2", "reply_to": "m1", "mentions": ["2"]}),
    (lambda: bridge.send_file("1", "/tmp/a.jpg"), "send", {"recipient": "1", "media_path": "/tmp/a.jpg"}),
])
def test_calls_match_the_bridge_routes(fake_bridge: FakeBridge, call: Callable[[], Dict[str, Any]],
                                       path: str, payload: dict) -> None:
    assert call() == DONE
    assert fake_bridge.posts[0]["url"] == f"{WHATSAPP_API_BASE_URL}/{path}"
    assert fake_bridge.posts[0]["json"] == payload


@pytest.mark.parametrize("call", [
    lambda: bridge.mark_chat_read("c"),
    lambda: bridge.send_reaction("c", "m", "x"),
    lambda: bridge.edit_message("c", "m", "new"),
    lambda: bridge.delete_message("c", "m"),
    lambda: bridge.forward_message("c", "m", "1"),
    lambda: bridge.add_group_participants("g", ["1"]),
    lambda: bridge.send_poll("c", "Q?", ["a", "b"]),
    lambda: bridge.set_typing("c", "typing"),
    lambda: bridge.send_message("c", "hi"),
    lambda: bridge.send_file("c", "/tmp/x.ogg"),
])
def test_read_only_refuses_writes(monkeypatch: pytest.MonkeyPatch, fake_bridge: FakeBridge,
                                  call: Callable[[], Dict[str, Any]]) -> None:
    monkeypatch.setattr(config, "READ_ONLY", True)
    assert call() == {"success": False, "message": READ_ONLY_MSG}
    assert fake_bridge.posts == []


def test_read_only_still_allows_reads(monkeypatch: pytest.MonkeyPatch, fake_bridge: FakeBridge) -> None:
    monkeypatch.setattr(config, "READ_ONLY", True)
    assert bridge.get_group_participants("g") == DONE
    assert bridge.get_last_seen("1") == DONE


def test_download_media(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(body={"success": True, "message": "/media/a.jpg"})
    assert bridge.download_media("m1", "c") == {
        "success": True, "message": "Media downloaded successfully", "file_path": "/media/a.jpg",
    }
    assert fake_bridge.posts[0]["json"] == {"message_id": "m1", "chat_jid": "c"}


def test_download_media_failure_keeps_the_reason(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(status_code=500, body={"success": False, "message": "expired"})
    assert bridge.download_media("m1", "c") == {"success": False, "message": "Failed to download media: expired"}
