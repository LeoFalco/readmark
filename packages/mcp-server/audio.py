"""Voice messages: sending any audio file as a WhatsApp voice note, and transcribing received ones locally."""
import os
import subprocess
import tempfile
from functools import cache
from typing import Any, Dict

import bridge


def convert_to_opus_ogg_temp(input_file: str) -> str:
    """Convert an audio file to Opus in an Ogg container, in a temporary file the caller removes.

    Raises FileNotFoundError when the input does not exist and RuntimeError when ffmpeg fails.
    """
    if not os.path.isfile(input_file):
        raise FileNotFoundError(f"Input file not found: {input_file}")

    temp_file = tempfile.NamedTemporaryFile(suffix=".ogg", delete=False)
    temp_file.close()

    cmd = [
        "ffmpeg",
        "-i", input_file,
        "-c:a", "libopus",
        "-b:a", "32k",
        "-ar", "24000",
        "-application", "voip",
        "-vbr", "on",
        "-compression_level", "10",
        "-frame_duration", "60",
        "-y",
        temp_file.name
    ]

    try:
        subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=True)
        return temp_file.name
    except Exception as e:
        os.unlink(temp_file.name)
        if isinstance(e, FileNotFoundError):
            raise RuntimeError("ffmpeg is not installed") from e
        if isinstance(e, subprocess.CalledProcessError):
            raise RuntimeError(f"ffmpeg failed: {e.stderr}") from e
        raise


def send_audio_message(recipient: str, media_path: str) -> Dict[str, Any]:
    """Send any audio file as a WhatsApp audio message to the specified recipient. For group messages use the JID. If it errors due to ffmpeg not being installed, use send_file instead.

    Args:
        recipient: The recipient - either a phone number with country code but no + or other symbols,
                 or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
        media_path: The absolute path to the audio file to send (will be converted to Opus .ogg if it's not a .ogg file)
    """
    # Nothing to convert when the file is already Ogg Opus, or when read-only mode will refuse the send.
    if media_path.endswith(".ogg") or bridge.write_refused():
        return bridge.send_file(recipient, media_path)
    try:
        send_path = convert_to_opus_ogg_temp(media_path)
    except Exception as e:
        return {"success": False, "message": f"Error converting file to opus ogg: {e}"}
    try:
        return bridge.send_file(recipient, send_path)
    finally:
        os.unlink(send_path)


@cache
def whisper_model():
    # The first call downloads the model (~1.6 GB) from Hugging Face.
    from faster_whisper import WhisperModel
    return WhisperModel("large-v3-turbo", compute_type="int8")


def transcribe_audio(message_id: str, chat_jid: str) -> Dict[str, Any]:
    """Download the audio of a message and return its transcription in Portuguese, done locally with faster-whisper.

    Args:
        message_id: ID of the audio message
        chat_jid: JID of the chat the message is in

    Returns:
        A dictionary with success, the transcribed text and the path of the downloaded file
    """
    download = bridge.download_media(message_id, chat_jid)
    if not download["success"]:
        return download
    file_path = download["file_path"]
    try:
        segments, _ = whisper_model().transcribe(file_path, language="pt")
        text = "".join(s.text for s in segments).strip()
    except Exception as e:
        return {"success": False, "message": f"Transcription failed: {e}", "file_path": file_path}
    return {"success": True, "text": text, "file_path": file_path}
