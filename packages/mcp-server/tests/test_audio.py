import os
import subprocess
import sys
import types
from pathlib import Path
from typing import Any, List

import pytest

import audio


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
    out = audio.convert_to_opus_ogg_temp(source, bitrate="16k", sample_rate=16000)
    try:
        assert out.endswith(".ogg") and os.path.exists(out)
        cmd = calls[0]
        assert cmd[:3] == ["ffmpeg", "-i", source]
        assert cmd[cmd.index("-c:a") + 1] == "libopus"
        assert cmd[cmd.index("-b:a") + 1] == "16k"
        assert cmd[cmd.index("-ar") + 1] == "16000"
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
    with pytest.raises(FileNotFoundError):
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
