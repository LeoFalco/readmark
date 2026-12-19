package whatsapp

// Tool is the name and the description of an MCP tool, the same in every server that offers it.
type Tool struct {
	Name        string
	Description string
}

var (
	GroupParticipantsTool = Tool{"get_group_participants", `List the members of a WhatsApp group: count, then one "name (number)" per line.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)`}

	AddGroupParticipantsTool = Tool{"add_group_participants", `Add people to a WhatsApp group. Requires being an admin of the group.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    participants: Phone numbers with country code (no + or symbols) or contact JIDs`}

	LeaveGroupTool = Tool{"leave_group", `Leave a WhatsApp group. Only someone in the group, or an invite link, can bring you back, so confirm with the user first.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)`}
)
