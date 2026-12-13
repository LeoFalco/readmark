import os
import subprocess
import sys
import types
from pathlib import Path
from typing import Any, List, Optional

import pytest

import audio
import config
from conftest import FakeBridge, FakeResponse


@pytest.fixture
def source(tmp_path: Path) -> str:
    path = tmp_path / "voice.mp3"
    path.write_bytes(b"x")
    return str(path)


def test_convert_runs_ffmpeg_to_temp_ogg(monkeypatch: pytest.MonkeyPatch, source: str) -> None:
    calls: List[List[str]] = []

    def run(cmd: List[str], **kwargs: Any) -> None:
        calls.append(cmd)
        assert kwargs["check"] is True

    monkeypatch.setattr(subprocess, "run", run)
    out = audio.convert_to_opus_ogg_temp(source)
    try:
        assert out.endswith(".ogg") and os.path.exists(out)
        cmd = calls[0]
        assert cmd[:3] == ["ffmpeg", "-i", source]
        assert cmd[cmd.index("-c:a") + 1] == "libopus"
        assert cmd[-1] == out
    finally:
        os.unlink(out)


def test_convert_missing_input() -> None:
    with pytest.raises(FileNotFoundError):
        audio.convert_to_opus_ogg_temp("/nonexistent/voice.mp3")


def capture_temp_and_raise(error: Exception, outputs: List[str]):
    def run(cmd: List[str], **kwargs: Any) -> None:
        outputs.append(cmd[-1])
        raise error
    return run


def test_convert_ffmpeg_failure_removes_temp(monkeypatch: pytest.MonkeyPatch, source: str) -> None:
    outputs: List[str] = []
    error = subprocess.CalledProcessError(1, "ffmpeg", stderr="bad codec")
    monkeypatch.setattr(subprocess, "run", capture_temp_and_raise(error, outputs))
    with pytest.raises(RuntimeError, match="bad codec"):
        audio.convert_to_opus_ogg_temp(source)
    assert not os.path.exists(outputs[0])


def test_convert_without_ffmpeg_raises_and_removes_temp(monkeypatch: pytest.MonkeyPatch, source: str) -> None:
    outputs: List[str] = []
    monkeypatch.setattr(subprocess, "run", capture_temp_and_raise(FileNotFoundError("ffmpeg"), outputs))
    with pytest.raises(RuntimeError, match="ffmpeg is not installed"):
        audio.convert_to_opus_ogg_temp(source)
    assert not os.path.exists(outputs[0])


def test_whisper_model_is_loaded_once(monkeypatch: pytest.MonkeyPatch) -> None:
    created: List[tuple] = []

    class FakeWhisperModel:
        def __init__(self, name: str, compute_type: str) -> None:
            created.append((name, compute_type))

    fake_module = types.ModuleType("faster_whisper")
    setattr(fake_module, "WhisperModel", FakeWhisperModel)
    monkeypatch.setitem(sys.modules, "faster_whisper", fake_module)
    audio.whisper_model.cache_clear()
    try:
        first = audio.whisper_model()
        assert audio.whisper_model() is first
        assert created == [("large-v3-turbo", "int8")]
    finally:
        audio.whisper_model.cache_clear()


def test_send_audio_ogg_is_sent_as_is(tmp_path: Path, fake_bridge: FakeBridge) -> None:
    media = tmp_path / "voice.ogg"
    media.write_bytes(b"x")
    assert audio.send_audio_message("123", str(media)) == {"success": True, "message": "done"}
    assert fake_bridge.posts[0]["json"] == {"recipient": "123", "media_path": str(media)}
    assert media.exists()


def test_send_audio_converts_and_removes_temp(tmp_path: Path, monkeypatch: pytest.MonkeyPatch,
                                              fake_bridge: FakeBridge, source: str) -> None:
    converted = tmp_path / "converted.ogg"

    def convert(path: str) -> str:
        assert path == source
        converted.write_bytes(b"ogg")
        return str(converted)

    monkeypatch.setattr(audio, "convert_to_opus_ogg_temp", convert)
    assert audio.send_audio_message("123", source) == {"success": True, "message": "done"}
    assert fake_bridge.posts[0]["json"]["media_path"] == str(converted)
    assert not converted.exists() and os.path.exists(source)


def test_send_audio_read_only_skips_conversion(monkeypatch: pytest.MonkeyPatch, fake_bridge: FakeBridge, source: str) -> None:
    monkeypatch.setattr(config, "READ_ONLY", True)
    monkeypatch.setattr(subprocess, "run", lambda *a, **k: pytest.fail("ffmpeg ran in read-only mode"))
    assert audio.send_audio_message("123", source) == {"success": False, "message": config.READ_ONLY_MSG}
    assert fake_bridge.posts == []


def test_send_audio_conversion_failure(monkeypatch: pytest.MonkeyPatch, fake_bridge: FakeBridge, source: str) -> None:
    def convert(path: str) -> str:
        raise RuntimeError("no ffmpeg")

    monkeypatch.setattr(audio, "convert_to_opus_ogg_temp", convert)
    result = audio.send_audio_message("123", source)
    assert result["success"] is False and "no ffmpeg" in result["message"]
    assert fake_bridge.posts == []


class Segment:
    def __init__(self, text: str) -> None:
        self.text = text


class FakeModel:
    def __init__(self, error: Optional[Exception] = None) -> None:
        self.error = error
        self.calls: List[Any] = []

    def transcribe(self, path: str, language: str):
        self.calls.append((path, language))
        if self.error:
            raise self.error
        return iter([Segment(" Hello"), Segment(" world ")]), None


@pytest.fixture
def downloaded(fake_bridge: FakeBridge) -> FakeBridge:
    fake_bridge.response = FakeResponse(body={"success": True, "message": "/media/a.ogg"})
    return fake_bridge


@pytest.mark.usefixtures("downloaded")
def test_transcribe_audio(monkeypatch: pytest.MonkeyPatch) -> None:
    model = FakeModel()
    monkeypatch.setattr(audio, "whisper_model", lambda: model)
    assert audio.transcribe_audio("m1", "c") == {"success": True, "text": "Hello world", "file_path": "/media/a.ogg"}
    assert model.calls == [("/media/a.ogg", "pt")]


@pytest.mark.usefixtures("downloaded")
def test_transcribe_audio_failure(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(audio, "whisper_model", lambda: FakeModel(RuntimeError("corrupt")))
    assert audio.transcribe_audio("m1", "c") == {
        "success": False, "message": "Transcription failed: corrupt", "file_path": "/media/a.ogg",
    }


def test_transcribe_audio_download_failure(fake_bridge: FakeBridge) -> None:
    fake_bridge.response = FakeResponse(status_code=500, body={"success": False, "message": "expired"})
    assert audio.transcribe_audio("m1", "c") == {"success": False, "message": "Failed to download media: expired"}
