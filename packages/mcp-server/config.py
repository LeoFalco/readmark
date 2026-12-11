"""Server paths and options: where the bridge database and token live, and read-only mode."""
import os

MESSAGES_DB_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge', 'store', 'messages.db')

SESSION_DB_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge', 'store', 'whatsapp.db')

WHATSAPP_API_BASE_URL = "http://localhost:8080/api"

# Bridge path relative to this file, so the instructions stay correct if the repository is moved.
BRIDGE_DIR = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge'))

# Server directory, for the instructions that tell how to run watch.py.
SERVER_DIR = os.path.dirname(os.path.abspath(__file__))

BRIDGE_DOWN = ("WhatsApp bridge is down (localhost:8080). Start it with "
               f"`cd {BRIDGE_DIR} && ./whatsapp-bridge`.")

TOKEN_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge', 'store', 'api_token')

# Read-only mode: with WHATSAPP_MCP_READ_ONLY=1 in the MCP environment, nothing is sent or marked as read.
# Guards against an incoming message tricking the agent into sending something.
READ_ONLY = os.environ.get("WHATSAPP_MCP_READ_ONLY") == "1"

READ_ONLY_MSG = "WhatsApp MCP is in read-only mode (WHATSAPP_MCP_READ_ONLY=1): nothing was sent."
