from pathlib import Path
from typing import Callable, Tuple

import pytest
import requests

import audio
import bridge
from config import BRIDGE_DOWN, READ_ONLY_MSG, WHATSAPP_API_BASE_URL
from conftest import FakeBridge, FakeResponse


def test_auth_headers_reads_token(tmp_path: Path) -> None:
    (tmp_path / "api_token").write_text("secret\n")
    assert bridge.auth_headers() == {"Authorization": "Bearer secret"}


def test_auth_headers_without_token() -> None:
    assert bridge.auth_headers() == {}


def test_bridge_post_sends_token_and_payload(tmp_path: Path, fake_bridge: FakeBridge) -> None:
    (tmp_path / "api_token").write_text("secret")
    assert bridge.bridge_post("react", {"a": 1}, timeout=5) == (True, "done")
    assert fake_bridge.posts == [{
        "url": f"{WHATSAPP_API_BASE_URL}/react",
        "json": {"a": 1},
        "headers": {"Authorization": "Bearer secret"},
        "timeout": 5,
    }]


def test_bridge_post_json_without_fields(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(body={})
    assert bridge.bridge_post("x", {}) == (False, "Unknown response")


def test_bridge_post_non_json_error(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(status_code=401, text="unauthorized\n", content_type="text/plain")
    assert bridge.bridge_post("x", {}) == (False, "Error: HTTP 401 - unauthorized")


def test_bridge_post_connection_error(fake_bridge: FakeBridge) -> None:
    fake_bridge.error = requests.ConnectionError()
    assert bridge.bridge_post("x", {}) == (False, BRIDGE_DOWN)


def test_bridge_post_other_request_error(fake_bridge: FakeBridge) -> None:
    fake_bridge.error = requests.Timeout("too slow")
    assert bridge.bridge_post("x", {}) == (False, "Request error: too slow")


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
    (lambda: bridge.request_chat_history("c", 10), "request_history", {"chat_jid": "c", "count": 10}),
    (lambda: bridge.set_typing("c", "recording"), "typing", {"chat_jid": "c", "state": "recording"}),
    (lambda: bridge.get_last_seen("1"), "last_seen", {"recipient": "1"}),
])
def test_simple_calls_post_payload(fake_bridge: FakeBridge, call: Callable[[], Tuple[bool, str]],
                                   path: str, payload: dict) -> None:
    assert call() == (True, "done")
    assert fake_bridge.posts[0]["url"].endswith(f"/{path}")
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
    lambda: bridge.send_file("c", "/tmp/x"),
    lambda: bridge.send_audio_message("c", "/tmp/x"),
])
def test_read_only_refuses_writes(monkeypatch: pytest.MonkeyPatch, fake_bridge: FakeBridge,
                                  call: Callable[[], Tuple[bool, str]]) -> None:
    monkeypatch.setattr(bridge, "READ_ONLY", True)
    assert call() == (False, READ_ONLY_MSG)
    assert fake_bridge.posts == []


def test_read_only_still_allows_reads(monkeypatch: pytest.MonkeyPatch, fake_bridge: FakeBridge) -> None:
    monkeypatch.setattr(bridge, "READ_ONLY", True)
    assert bridge.get_group_participants("g") == (True, "done")
    assert bridge.get_last_seen("1") == (True, "done")


@pytest.mark.parametrize("health, reason", [
    ({"logged_in": False, "connected": False}, "logged out"),
    ({"logged_in": True, "connected": False}, "not connected"),
])
def test_bridge_health_reports_state(fake_bridge: FakeBridge, health: dict, reason: str) -> None:
    fake_bridge.health = health
    ok, message = bridge.bridge_health()
    assert not ok and reason in message


def test_bridge_health_down(fake_bridge: FakeBridge) -> None:
    fake_bridge.error = requests.ConnectionError()
    assert bridge.bridge_health() == (False, BRIDGE_DOWN)


def test_send_message_payload(fake_bridge: FakeBridge) -> None:
    assert bridge.send_message("123", "hi @456", reply_to="m1", mentions=["456"]) == (True, "done")
    assert fake_bridge.posts[0]["json"] == {"recipient": "123", "message": "hi @456", "reply_to": "m1", "mentions": ["456"]}


def test_send_message_minimal_payload(fake_bridge: FakeBridge) -> None:
    bridge.send_message("123", "hi")
    assert fake_bridge.posts[0]["json"] == {"recipient": "123", "message": "hi"}


def test_send_message_requires_recipient(fake_bridge: FakeBridge) -> None:
    assert bridge.send_message("", "hi") == (False, "Recipient must be provided")


def test_send_message_stops_when_unhealthy(fake_bridge: FakeBridge) -> None:
    fake_bridge.health = {"logged_in": True, "connected": False}
    ok, _ = bridge.send_message("123", "hi")
    assert not ok
    assert fake_bridge.posts == []


def test_send_file(tmp_path: Path, fake_bridge: FakeBridge) -> None:
    media = tmp_path / "photo.jpg"
    media.write_bytes(b"x")
    assert bridge.send_file("123", str(media)) == (True, "done")
    assert fake_bridge.posts[0]["json"] == {"recipient": "123", "media_path": str(media)}
    assert fake_bridge.posts[0]["timeout"] == bridge.MEDIA_SEND_TIMEOUT


@pytest.mark.parametrize("send", [bridge.send_file, bridge.send_audio_message])
def test_media_validation(tmp_path: Path, fake_bridge: FakeBridge, send: Callable[[str, str], Tuple[bool, str]]) -> None:
    missing = str(tmp_path / "nope.jpg")
    assert send("", missing) == (False, "Recipient must be provided")
    assert send("123", "") == (False, "Media path must be provided")
    assert send("123", missing) == (False, f"Media file not found: {missing}")
    assert fake_bridge.posts == []


def test_send_audio_ogg_is_sent_as_is(tmp_path: Path, fake_bridge: FakeBridge) -> None:
    media = tmp_path / "voice.ogg"
    media.write_bytes(b"x")
    assert bridge.send_audio_message("123", str(media)) == (True, "done")
    assert fake_bridge.posts[0]["json"]["media_path"] == str(media)
    assert media.exists()


def test_send_audio_converts_and_removes_temp(tmp_path: Path, monkeypatch: pytest.MonkeyPatch,
                                              fake_bridge: FakeBridge) -> None:
    media = tmp_path / "voice.mp3"
    media.write_bytes(b"x")
    converted = tmp_path / "converted.ogg"

    def convert(path: str) -> str:
        assert path == str(media)
        converted.write_bytes(b"ogg")
        return str(converted)

    monkeypatch.setattr(audio, "convert_to_opus_ogg_temp", convert)
    assert bridge.send_audio_message("123", str(media)) == (True, "done")
    assert fake_bridge.posts[0]["json"]["media_path"] == str(converted)
    assert not converted.exists()
    assert media.exists()


def test_send_audio_conversion_failure(tmp_path: Path, monkeypatch: pytest.MonkeyPatch,
                                       fake_bridge: FakeBridge) -> None:
    media = tmp_path / "voice.mp3"
    media.write_bytes(b"x")

    def convert(path: str) -> str:
        raise RuntimeError("no ffmpeg")

    monkeypatch.setattr(audio, "convert_to_opus_ogg_temp", convert)
    ok, message = bridge.send_audio_message("123", str(media))
    assert not ok and "no ffmpeg" in message
    assert fake_bridge.posts == []


def test_download_media_success(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(body={"success": True, "path": "/media/a.jpg"})
    assert bridge.download_media("m1", "c") == "/media/a.jpg"
    assert fake_bridge.posts[0]["json"] == {"message_id": "m1", "chat_jid": "c"}
    assert fake_bridge.posts[0]["url"] == f"{WHATSAPP_API_BASE_URL}/download"


@pytest.mark.parametrize("response, error", [
    (FakeResponse(body={"success": False, "message": "expired"}), None),
    (FakeResponse(status_code=500, text="boom"), None),
    (FakeResponse(), requests.ConnectionError()),
    (FakeResponse(), ValueError("bad json")),
])
def test_download_media_failures(fake_bridge: FakeBridge, response: FakeResponse, error: Exception) -> None:
    fake_bridge.response = response
    fake_bridge.error = error
    assert bridge.download_media("m1", "c") is None
