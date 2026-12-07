"""Caminhos e opções do servidor: onde ficam o banco e o token da ponte, e o modo só leitura."""
import os

MESSAGES_DB_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge', 'store', 'messages.db')

SESSION_DB_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge', 'store', 'whatsapp.db')

WHATSAPP_API_BASE_URL = "http://localhost:8080/api"

# Caminho da ponte a partir deste arquivo, para a orientação continuar certa se o repositório mudar de lugar.
BRIDGE_DIR = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge'))

BRIDGE_DOWN = ("Ponte do WhatsApp fora do ar (localhost:8080). Suba com "
               f"`cd {BRIDGE_DIR} && ./whatsapp-bridge`.")

TOKEN_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bridge', 'store', 'api_token')

# Modo só leitura: com WHATSAPP_MCP_READ_ONLY=1 no ambiente do MCP, nada é enviado nem marcado como lido.
# Protege contra uma mensagem recebida induzir o agente a mandar algo.
READ_ONLY = os.environ.get("WHATSAPP_MCP_READ_ONLY") == "1"

READ_ONLY_MSG = "MCP do WhatsApp em modo só leitura (WHATSAPP_MCP_READ_ONLY=1): nada foi enviado."
