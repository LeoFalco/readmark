"""Server paths and options: where the bridge database and token live, and read-only mode."""
import os

SERVER_DIR = os.path.dirname(os.path.abspath(__file__))
BRIDGE_DIR = os.path.abspath(os.path.join(SERVER_DIR, '..', 'bridge'))
STORE_DIR = os.path.join(BRIDGE_DIR, 'store')

MESSAGES_DB_PATH = os.path.join(STORE_DIR, 'messages.db')
SESSION_DB_PATH = os.path.join(STORE_DIR, 'whatsapp.db')
TOKEN_PATH = os.path.join(STORE_DIR, 'api_token')

WHATSAPP_API_BASE_URL = "http://localhost:8080/api"

BRIDGE_START = f"cd {BRIDGE_DIR} && ./whatsapp-bridge"
BRIDGE_DOWN = f"WhatsApp bridge is down (localhost:8080). Start it with `{BRIDGE_START}`."

# Guards against an incoming message tricking the agent into sending something.
READ_ONLY = os.environ.get("WHATSAPP_MCP_READ_ONLY") == "1"

READ_ONLY_MSG = "WhatsApp MCP is in read-only mode (WHATSAPP_MCP_READ_ONLY=1): nothing was sent."
