# Readmark

Readmark connects AI agents to your personal WhatsApp. You pair your number once in a web panel, then Claude, Codex or any MCP client can read and search your messages and, if you allow it, send them.

It is a hosted service in closed beta at <https://readmark.dpdns.org>, and this repository is everything needed to run your own.

Readmark is an independent hobby project. It is not affiliated with, endorsed by or sponsored by WhatsApp or Meta. It uses the unofficial WhatsApp Web protocol through [whatsmeow](https://github.com/tulir/whatsmeow).

> **Caution:** like many MCP servers, this one is subject to [the lethal trifecta](https://simonwillison.net/2025/Jun/16/the-lethal-trifecta/): a prompt injection in a message you receive could lead the agent to leak private data. Agents get read-only access unless you tick "Also allow sending" when you connect them.

## What you get

- **Panel**: sign in with GitHub or Google, pair one WhatsApp number with a QR code or an 8 character code, see the session status, unpair.
- **Remote MCP server** at `/mcp` (Streamable HTTP) protected by OAuth 2.1. Each agent asks for consent; access is `wa:read` by default and `wa:send` only when you grant it. Connected agents are listed in the panel and can be revoked.
- **REST API** at `/v1/...` with personal API keys created in the panel.
- **Privacy limits**: messages are kept 7 days, media is never stored (it is downloaded on demand), and every account's data is isolated in Postgres with row level security. Errors and session recordings of the panel go to Sentry with the account's name and email, never with message content, API keys, pairing codes or phone numbers.

## Connect an agent

Pair your number in the panel first. The Agents page shows these steps with your server address filled in.

**Claude Code:**

```bash
claude mcp add --transport http readmark https://readmark.dpdns.org/mcp
```

Then run `/mcp` in Claude Code and choose readmark to sign in.

**Claude (web and desktop):** Settings > Connectors > Add custom connector, and paste `https://readmark.dpdns.org/mcp`.

**Codex**, in `~/.codex/config.toml`, followed by `codex mcp login readmark`:

```toml
[mcp_servers.readmark]
url = "https://readmark.dpdns.org/mcp"
```

## Tools

| Area | Tools |
| --- | --- |
| Read and search | `list_chats`, `get_chat`, `list_unread_chats`, `list_messages`, `get_message_context`, `search_contacts`, `get_direct_chat_by_contact`, `get_contact_chats`, `get_last_interaction`, `get_last_seen`, `request_chat_history` |
| Send (needs `wa:send`) | `send_message`, `create_upload`, `send_file`, `send_audio_message`, `send_poll`, `forward_message`, `send_reaction`, `set_typing`, `mark_chat_read` |
| Change your messages (needs `wa:send`) | `edit_message`, `delete_message` |
| Groups and contacts | `get_group_participants`, `create_group`, `add_group_participants`, `get_group_invite_link`, `set_group_photo`, `set_group_description`, `leave_group`, `check_whatsapp_numbers`, `get_poll_votes` |
| Media | `download_media` |
| Incoming messages | `wait_for_messages` |

Reads come from the messages Readmark stored and work while the phone is offline. Sending, media downloads, reactions and read marks need the session to be connected.

## REST API

Create a key under API keys in the panel and send it as a bearer token:

```bash
curl -H "Authorization: Bearer $READMARK_API_KEY" https://readmark.dpdns.org/v1/chats
```

| Route | What it does | Scope |
| --- | --- | --- |
| `GET /v1/session` | Status of the WhatsApp session | `wa:read` |
| `GET /v1/chats` | List chats | `wa:read` |
| `GET /v1/chats/{jid}/messages` | Messages of a chat | `wa:read` |
| `GET /v1/messages/{id}?chat=` | One message | `wa:read` |
| `POST /v1/messages` | Send a text message | `wa:send` |

Each account is limited to 60 requests per minute across `/mcp` and `/v1`, and 200 sent messages per day.

## Run it yourself

Readmark is one Go binary (`cmd/readmark`) plus Postgres.

```bash
git clone https://github.com/LeoFalco/readmark.git
cd readmark
scripts/dev.sh
```

`scripts/dev.sh` starts Postgres in Docker and the server from source on <http://localhost:8080>. It needs Docker and Go (version in [`go.mod`](go.mod)). To sign in locally, put the client ID and secret of a GitHub or Google OAuth app in `.env.dev`; [docs/deploy.md](docs/deploy.md#local-development) has the details.

- [docs/deploy.md](docs/deploy.md): production on a small VM with Docker Compose, a managed Postgres, the OAuth apps, the domain and the GitHub Actions deploy.
- [docs/design.md](docs/design.md): architecture, data isolation, OAuth, limits.

## Local server

The repository also holds the original single-account version, which runs on your machine with SQLite and no hosted service (`packages/`). It adds local voice note transcription and a webhook for new messages. See [docs/local-server.md](docs/local-server.md).

## Contributing

Issues and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first and run `npm run preflight` before opening a pull request.

## Acknowledgments

This project started from [lharries/whatsapp-mcp](https://github.com/lharries/whatsapp-mcp), created by [Luke Harries](https://github.com/lharries), whose original design made it possible. It is now developed independently by [Leonardo Falco](https://github.com/LeoFalco).

It is built on [whatsmeow](https://github.com/tulir/whatsmeow), and transcribes audio with [whisper.cpp](https://github.com/ggml-org/whisper.cpp).

## License

[MIT](LICENSE).
