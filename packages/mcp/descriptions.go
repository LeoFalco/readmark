// Tool descriptions, which clients show to the model. TestDescriptionsMatchTheSchemas checks the Args
// sections against the argument structs.
package main

var toolDescriptions = map[string]string{
	"search_contacts": `Search WhatsApp contacts by name or phone number.

Args:
    query: Search term to match against contact names or phone numbers`,
	"list_messages": `Get WhatsApp messages matching specified criteria with optional context.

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
    context_after: Number of messages to include after each match (default 1)`,
	"list_chats": `Get WhatsApp chats matching specified criteria.

Args:
    query: Optional search term to filter chats by name or JID
    limit: Maximum number of chats to return (default 20)
    page: Page number for pagination (default 0)
    include_last_message: Whether to include the last message in each chat (default True)
    sort_by: Field to sort results by, either "last_active" or "name" (default "last_active")`,
	"get_chat": `Get WhatsApp chat metadata by JID.

Args:
    chat_jid: The JID of the chat to retrieve
    include_last_message: Whether to include the last message (default True)`,
	"get_direct_chat_by_contact": `Get WhatsApp chat metadata by sender phone number.

Args:
    sender_phone_number: The phone number to search for`,
	"get_contact_chats": `Get all WhatsApp chats involving the contact.

Args:
    jid: The contact's JID to search for
    limit: Maximum number of chats to return (default 20)
    page: Page number for pagination (default 0)`,
	"get_last_interaction": `Get most recent WhatsApp message involving the contact.

Args:
    jid: The JID of the contact to search for`,
	"get_message_context": `Get context around a specific WhatsApp message.

Args:
    message_id: The ID of the message to get context for
    before: Number of messages to include before the target message (default 5)
    after: Number of messages to include after the target message (default 5)
    chat_jid: Optional chat JID of the message, needed when the same ID exists in more than one chat`,
	"list_unread_chats": `List chats with unread incoming messages, most recent first.

A chat counts as read up to the owner's last read receipt (reading on the phone)
or the owner's last sent message in it, whichever is later.

Args:
    limit: Maximum number of chats to return (default 20)`,
	"send_message": `Send a WhatsApp message to a person or group. For group chats use the JID.

Args:
    recipient: The recipient - either a phone number with country code but no + or other symbols,
             or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
    message: The message text to send
    reply_to: Optional message ID (from list_messages) to reply quoting it
    mentions: Optional phone numbers or JIDs to mention; the text must contain "@<number>" for each`,
	"send_file": `Send a file such as a picture, raw audio, video or document via WhatsApp to the specified recipient. For group messages use the JID.

Args:
    recipient: The recipient - either a phone number with country code but no + or other symbols,
             or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
    media_path: The absolute path to the media file to send (image, video, document)`,
	"download_media": `Download media from a WhatsApp message and get the local file path.

Args:
    message_id: The ID of the message containing the media
    chat_jid: The JID of the chat containing the message

Returns:
    A dictionary containing success status, a status message, and the file path if successful`,
	"mark_chat_read": `Mark the unread incoming messages of a chat as read. Senders will see the blue ticks.

Args:
    chat_jid: The JID of the chat (from list_unread_chats or list_chats)`,
	"send_reaction": `React to a message with an emoji. An empty emoji removes the reaction.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (from list_messages)
    emoji: A single emoji, e.g. "👍", or "" to remove`,
	"edit_message": `Replace the text of a text message you sent, up to 15 minutes after sending it.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (returned by send_message)
    message: The new text`,
	"delete_message": `Delete a message you sent for everyone in the chat, up to 60 hours after sending it. It cannot be undone.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (returned by send_message)`,
	"set_typing": `Show "typing…" or "recording audio…" in a chat while working out a reply, or stop it.
WhatsApp hides the indicator by itself after a while, or when a message is sent; call again to keep it.
Always finish with state "paused": until then the account shows as online and the phone gets no notifications.

Args:
    chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
    state: "typing", "recording" (audio) or "paused" to stop`,
	"get_last_seen": `Tell whether a contact is online now and, if not, when they were last seen.
The contact's privacy settings (or yours) may hide the last seen; then the answer says so.
Takes a few seconds, and shows your account as online for that time.

Args:
    recipient: Phone number with country code (no + or symbols) or the contact JID`,
	"forward_message": `Forward a text, image, video, audio or document message to another chat, shown with WhatsApp's "Forwarded" label.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (from list_messages)
    recipient: A phone number with country code but no + or other symbols, or a JID (group JIDs end with @g.us)`,
	"add_group_participants": `Add people to a WhatsApp group. Requires being an admin of the group.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    participants: Phone numbers with country code (no + or symbols) or contact JIDs`,
	"send_poll": `Send a native WhatsApp poll to a chat or group.

Args:
    chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
    question: The poll question
    options: 2 to 12 answer options
    selectable_count: How many options each person may pick; 1 = single choice, 0 = any number`,
	"get_poll_votes": `Show who voted what in a poll sent with send_poll and, in groups, who has not voted yet.
Only votes received while the bridge was running are known.

Args:
    chat_jid: The chat JID; uses the latest poll sent there when poll_id is empty
    poll_id: The poll message ID returned by send_poll`,
	"get_group_participants": `List the members of a WhatsApp group: count, then one "name (number)" per line.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)`,
	"check_whatsapp_numbers": `Check whether phone numbers are on WhatsApp, one line per number.

A registered number comes with the JID WhatsApp resolved for it, which can differ from the number
given (for example a Brazilian mobile with or without the ninth digit); send to that JID. Business
accounts also show their verified name.

Args:
    phones: Phone numbers with the country code, e.g. ["5511999990000"]`,
	"request_chat_history": `Ask the phone for messages older than the oldest one stored for a chat, then read them with list_messages.
The phone must be online. Waits up to 45 s for the answer and reports how many older messages were stored.
Call again to go further back.

Args:
    chat_jid: The JID of the chat (from list_chats); the chat needs at least one stored message
    count: How many older messages to ask for (default 50)`,
	"send_audio_message": `Send any audio file as a WhatsApp audio message to the specified recipient. For group messages use the JID. If it errors due to ffmpeg not being installed, use send_file instead.

Args:
    recipient: The recipient - either a phone number with country code but no + or other symbols,
             or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")
    media_path: The absolute path to the audio file to send (will be converted to Opus .ogg if it's not a .ogg file)`,
	"transcribe_audio": `Download the audio of a message and return its transcription in Portuguese, done locally with whisper.cpp.

Args:
    message_id: ID of the audio message
    chat_jid: JID of the chat the message is in

Returns:
    A dictionary with success, the transcribed text and the path of the downloaded file`,
	"watch_chats": `Follow these chats: each new incoming message reaches Claude Code as a channel event. Replaces any earlier watch.

Args:
    chat_jids: The JIDs of the chats to follow (from list_chats)`,
	"unwatch_chats": `Stop following the chats set with watch_chats.`,
	"wait_for_messages": `Block this session until an incoming message arrives or the time runs out.
Prefer ` + "`" + `whatsapp-mcp-server watch` + "`" + ` running in the background (or ` + "`" + `watch_chats` + "`" + ` in Claude Code as a channel). Use this only in a
client without background runs, calling it again with the returned ` + "`" + `cursor` + "`" + `. When a message arrives, draft
the reply and show it to the user, without sending it.

Args:
    chat_jids: Only wait for messages from these chats; all chats when omitted
    timeout_seconds: How long to wait before returning with timed_out true (default 50)
    cursor: The cursor returned by the previous call; omit on the first call

Returns:
    A dictionary with the new incoming messages, the cursor to resume from, and timed_out`,
}
