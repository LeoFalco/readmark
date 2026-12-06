import os
import shutil
from typing import List, Dict, Any, Optional
from mcp.server.fastmcp import FastMCP
from whatsapp import (
    search_contacts as whatsapp_search_contacts,
    list_messages as whatsapp_list_messages,
    list_chats as whatsapp_list_chats,
    get_chat as whatsapp_get_chat,
    get_direct_chat_by_contact as whatsapp_get_direct_chat_by_contact,
    get_contact_chats as whatsapp_get_contact_chats,
    get_last_interaction as whatsapp_get_last_interaction,
    get_message_context as whatsapp_get_message_context,
    send_message as whatsapp_send_message,
    send_file as whatsapp_send_file,
    send_audio_message as whatsapp_audio_voice_message,
    download_media as whatsapp_download_media,
    list_unread_chats as whatsapp_list_unread_chats,
    mark_chat_read as whatsapp_mark_chat_read,
    send_reaction as whatsapp_send_reaction,
    add_group_participants as whatsapp_add_group_participants,
    send_poll as whatsapp_send_poll,
    get_poll_votes as whatsapp_get_poll_votes,
    get_group_participants as whatsapp_get_group_participants,
    BRIDGE_DIR
)

# Initialize FastMCP server
mcp = FastMCP("whatsapp", instructions=f"""Ponte do WhatsApp (processo Go que conecta ao WhatsApp e serve REST em 127.0.0.1:8080).
As leituras (list_messages, list_chats, search_contacts) vêm do SQLite e funcionam com a ponte parada; enviar, baixar mídia, reagir e marcar como lido precisam dela.

Ver se está de pé: `pgrep -fl whatsapp-bridge` (ou `lsof -i :8080`).
Subir: `cd {BRIDGE_DIR} && ./whatsapp-bridge`, em segundo plano (run_in_background). Esperar "REST server is running" no log antes de chamar as ferramentas.
Baixar: se foi subida nesta sessão, parar a tarefa em segundo plano (TaskStop); senão `pkill -f ./whatsapp-bridge`.
Recompilar depois de mexer no main.go: `cd {BRIDGE_DIR} && go build -o whatsapp-bridge .`

"Failed to download media" com a ponte de pé costuma ser URL expirada: a ponte pede reenvio ao celular; tentar de novo após alguns segundos.""")

@mcp.tool()
def search_contacts(query: str) -> List[Dict[str, Any]]:
    """Search WhatsApp contacts by name or phone number.
    
    Args:
        query: Search term to match against contact names or phone numbers
    """
    contacts = whatsapp_search_contacts(query)
    return contacts

@mcp.tool()
def list_messages(
    after: Optional[str] = None,
    before: Optional[str] = None,
    sender_phone_number: Optional[str] = None,
    chat_jid: Optional[str] = None,
    query: Optional[str] = None,
    limit: int = 20,
    page: int = 0,
    include_context: bool = True,
    context_before: int = 1,
    context_after: int = 1
) -> List[Dict[str, Any]]:
    """Get WhatsApp messages matching specified criteria with optional context.
    
    Args:
        after: Optional ISO-8601 formatted string to only return messages after this date
        before: Optional ISO-8601 formatted string to only return messages before this date
        sender_phone_number: Optional phone number to filter messages by sender
        chat_jid: Optional chat JID to filter messages by chat
        query: Optional search term to filter messages by content
        limit: Maximum number of messages to return (default 20)
        page: Page number for pagination (default 0)
        include_context: Whether to include messages before and after matches (default True)
        context_before: Number of messages to include before each match (default 1)
        context_after: Number of messages to include after each match (default 1)
    """
    messages = whatsapp_list_messages(
        after=after,
        before=before,
        sender_phone_number=sender_phone_number,
        chat_jid=chat_jid,
        query=query,
        limit=limit,
        page=page,
        include_context=include_context,
        context_before=context_before,
        context_after=context_after
    )
    return messages

@mcp.tool()
def list_chats(
    query: Optional[str] = None,
    limit: int = 20,
    page: int = 0,
    include_last_message: bool = True,
    sort_by: str = "last_active"
) -> List[Dict[str, Any]]:
    """Get WhatsApp chats matching specified criteria.
    
    Args:
        query: Optional search term to filter chats by name or JID
        limit: Maximum number of chats to return (default 20)
        page: Page number for pagination (default 0)
        include_last_message: Whether to include the last message in each chat (default True)
        sort_by: Field to sort results by, either "last_active" or "name" (default "last_active")
    """
    chats = whatsapp_list_chats(
        query=query,
        limit=limit,
        page=page,
        include_last_message=include_last_message,
        sort_by=sort_by
    )
    return chats

@mcp.tool()
def get_chat(chat_jid: str, include_last_message: bool = True) -> Dict[str, Any]:
    """Get WhatsApp chat metadata by JID.
    
    Args:
        chat_jid: The JID of the chat to retrieve
        include_last_message: Whether to include the last message (default True)
    """
    chat = whatsapp_get_chat(chat_jid, include_last_message)
    return chat

@mcp.tool()
def get_direct_chat_by_contact(sender_phone_number: str) -> Dict[str, Any]:
    """Get WhatsApp chat metadata by sender phone number.
    
    Args:
        sender_phone_number: The phone number to search for
    """
    chat = whatsapp_get_direct_chat_by_contact(sender_phone_number)
    return chat

@mcp.tool()
def get_contact_chats(jid: str, limit: int = 20, page: int = 0) -> List[Dict[str, Any]]:
    """Get all WhatsApp chats involving the contact.
    
    Args:
        jid: The contact's JID to search for
        limit: Maximum number of chats to return (default 20)
        page: Page number for pagination (default 0)
    """
    chats = whatsapp_get_contact_chats(jid, limit, page)
    return chats

@mcp.tool()
def get_last_interaction(jid: str) -> str:
    """Get most recent WhatsApp message involving the contact.
    
    Args:
        jid: The JID of the contact to search for
    """
    message = whatsapp_get_last_interaction(jid)
    return message

@mcp.tool()
def get_message_context(
    message_id: str,
    before: int = 5,
    after: int = 5
) -> Dict[str, Any]:
    """Get context around a specific WhatsApp message.
    
    Args:
        message_id: The ID of the message to get context for
        before: Number of messages to include before the target message (default 5)
        after: Number of messages to include after the target message (default 5)
    """
    context = whatsapp_get_message_context(message_id, before, after)
    return context

@mcp.tool()
def send_message(
    recipient: str,
    message: str,
    reply_to: Optional[str] = None,
    mentions: Optional[List[str]] = None
) -> Dict[str, Any]:
    """Send a WhatsApp message to a person or group. For group chats use the JID.

    Args:
        recipient: The recipient - either a phone number with country code but no + or other symbols,
                 or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
        message: The message text to send
        reply_to: Optional message ID (from list_messages) to reply quoting it
        mentions: Optional phone numbers or JIDs to mention; the text must contain "@<number>" for each

    Returns:
        A dictionary containing success status and a status message
    """
    # Validate input
    if not recipient:
        return {
            "success": False,
            "message": "Recipient must be provided"
        }
    
    # Call the whatsapp_send_message function with the unified recipient parameter
    success, status_message = whatsapp_send_message(recipient, message, reply_to, mentions)
    return {
        "success": success,
        "message": status_message
    }

@mcp.tool()
def send_file(recipient: str, media_path: str) -> Dict[str, Any]:
    """Send a file such as a picture, raw audio, video or document via WhatsApp to the specified recipient. For group messages use the JID.
    
    Args:
        recipient: The recipient - either a phone number with country code but no + or other symbols,
                 or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
        media_path: The absolute path to the media file to send (image, video, document)
    
    Returns:
        A dictionary containing success status and a status message
    """
    
    # Call the whatsapp_send_file function
    success, status_message = whatsapp_send_file(recipient, media_path)
    return {
        "success": success,
        "message": status_message
    }

@mcp.tool()
def send_audio_message(recipient: str, media_path: str) -> Dict[str, Any]:
    """Send any audio file as a WhatsApp audio message to the specified recipient. For group messages use the JID. If it errors due to ffmpeg not being installed, use send_file instead.
    
    Args:
        recipient: The recipient - either a phone number with country code but no + or other symbols,
                 or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
        media_path: The absolute path to the audio file to send (will be converted to Opus .ogg if it's not a .ogg file)
    
    Returns:
        A dictionary containing success status and a status message
    """
    success, status_message = whatsapp_audio_voice_message(recipient, media_path)
    return {
        "success": success,
        "message": status_message
    }

@mcp.tool()
def download_media(message_id: str, chat_jid: str) -> Dict[str, Any]:
    """Download media from a WhatsApp message and get the local file path.
    
    Args:
        message_id: The ID of the message containing the media
        chat_jid: The JID of the chat containing the message
    
    Returns:
        A dictionary containing success status, a status message, and the file path if successful
    """
    file_path = whatsapp_download_media(message_id, chat_jid)
    
    if file_path:
        return {
            "success": True,
            "message": "Media downloaded successfully",
            "file_path": file_path
        }
    else:
        return {
            "success": False,
            "message": "Failed to download media"
        }

@mcp.tool()
def transcribe_audio(message_id: str, chat_jid: str) -> Dict[str, Any]:
    """Baixa o áudio de uma mensagem e devolve a transcrição em português, feita na máquina com o mlx_whisper.

    Args:
        message_id: ID da mensagem de áudio
        chat_jid: JID da conversa da mensagem

    Returns:
        Dicionário com success, o texto transcrito e o caminho do arquivo baixado
    """
    file_path = whatsapp_download_media(message_id, chat_jid)
    if not file_path:
        return {"success": False, "message": "Falha ao baixar o áudio"}

    try:
        import mlx_whisper  # só existe em Mac com Apple Silicon (marcador no pyproject)
    except ImportError:
        return {"success": False, "message": "Transcrição exige Mac com Apple Silicon (mlx-whisper)", "file_path": file_path}

    # O mlx_whisper decodifica o áudio com o ffmpeg, e o MCP sobe sem o PATH do Homebrew.
    if not shutil.which("ffmpeg") and os.path.isdir("/opt/homebrew/bin"):
        os.environ["PATH"] += os.pathsep + "/opt/homebrew/bin"

    try:
        resultado = mlx_whisper.transcribe(
            file_path, path_or_hf_repo="mlx-community/whisper-large-v3-turbo", language="pt"
        )
    except Exception as e:
        return {"success": False, "message": f"Falha na transcrição: {e}", "file_path": file_path}

    return {"success": True, "text": resultado["text"].strip(), "file_path": file_path}

@mcp.tool()
def list_unread_chats(limit: int = 20) -> List[Dict[str, Any]]:
    """List chats with unread incoming messages, most recent first.

    A chat counts as read up to the owner's last read receipt (reading on the phone)
    or the owner's last sent message in it, whichever is later.

    Args:
        limit: Maximum number of chats to return (default 20)
    """
    return whatsapp_list_unread_chats(limit)

@mcp.tool()
def mark_chat_read(chat_jid: str) -> Dict[str, Any]:
    """Mark the unread incoming messages of a chat as read. Senders will see the blue ticks.

    Args:
        chat_jid: The JID of the chat (from list_unread_chats or list_chats)
    """
    success, status_message = whatsapp_mark_chat_read(chat_jid)
    return {"success": success, "message": status_message}

@mcp.tool()
def send_reaction(chat_jid: str, message_id: str, emoji: str) -> Dict[str, Any]:
    """React to a message with an emoji. An empty emoji removes the reaction.

    Args:
        chat_jid: The JID of the chat the message is in
        message_id: The message ID (from list_messages)
        emoji: A single emoji, e.g. "👍", or "" to remove
    """
    success, status_message = whatsapp_send_reaction(chat_jid, message_id, emoji)
    return {"success": success, "message": status_message}

@mcp.tool()
def add_group_participants(group_jid: str, participants: List[str]) -> Dict[str, Any]:
    """Add people to a WhatsApp group. Requires being an admin of the group.

    Args:
        group_jid: The group JID (ends with @g.us, from list_chats)
        participants: Phone numbers with country code (no + or symbols) or contact JIDs
    """
    success, status_message = whatsapp_add_group_participants(group_jid, participants)
    return {"success": success, "message": status_message}

@mcp.tool()
def send_poll(chat_jid: str, question: str, options: List[str], selectable_count: int = 1) -> Dict[str, Any]:
    """Send a native WhatsApp poll to a chat or group.

    Args:
        chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
        question: The poll question
        options: 2 to 12 answer options
        selectable_count: How many options each person may pick; 1 = single choice, 0 = any number
    """
    success, status_message = whatsapp_send_poll(chat_jid, question, options, selectable_count)
    return {"success": success, "message": status_message}

@mcp.tool()
def get_poll_votes(chat_jid: str = "", poll_id: str = "") -> Dict[str, Any]:
    """Show who voted what in a poll sent with send_poll and, in groups, who has not voted yet.
    Only votes received while the bridge was running are known.

    Args:
        chat_jid: The chat JID; uses the latest poll sent there when poll_id is empty
        poll_id: The poll message ID returned by send_poll
    """
    success, status_message = whatsapp_get_poll_votes(chat_jid, poll_id)
    return {"success": success, "message": status_message}

@mcp.tool()
def get_group_participants(group_jid: str) -> Dict[str, Any]:
    """List the members of a WhatsApp group: count, then one "name (number)" per line.

    Args:
        group_jid: The group JID (ends with @g.us, from list_chats)
    """
    success, status_message = whatsapp_get_group_participants(group_jid)
    return {"success": success, "message": status_message}

if __name__ == "__main__":
    # Initialize and run the server
    mcp.run(transport='stdio')