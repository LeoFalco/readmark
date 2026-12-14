// Contacts and names: the chats table and the address book that the WhatsApp session syncs.
package main

import (
	"database/sql"
	"slices"
	"strings"
)

const contactNameSQL = "COALESCE(NULLIF(c.full_name, ''), NULLIF(c.push_name, ''), NULLIF(c.business_name, ''))"

// counterparts is the other JID of the same person: the phone JID of an @lid, and the reverse.
func counterparts(jid string) []string {
	user, server, _ := strings.Cut(jid, "@")
	var query, suffix string
	switch server {
	case "lid":
		query, suffix = "SELECT pn FROM whatsmeow_lid_map WHERE lid = ?", "@s.whatsapp.net"
	case "s.whatsapp.net":
		query, suffix = "SELECT lid FROM whatsmeow_lid_map WHERE pn = ?", "@lid"
	default:
		return nil
	}
	var result []string
	for _, other := range sessionQuery(query, scanString, user) {
		result = append(result, other+suffix)
	}
	return result
}

// contactName is the name in the synced address book for a person JID, resolving the @lid through the phone number.
func contactName(jid string) *string {
	if strings.HasSuffix(jid, "@lid") {
		phones := counterparts(jid)
		if len(phones) == 0 {
			return nil
		}
		jid = phones[0]
	} else if !strings.HasSuffix(jid, "@s.whatsapp.net") {
		return nil
	}
	rows := sessionQuery("SELECT "+contactNameSQL+" FROM whatsmeow_contacts c WHERE c.their_jid = ?", scanNullString, jid)
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// senderName is the name for a message sender, which the bridge stores without the "@..." (number or LID).
func senderName(sender string) string {
	for _, jid := range []string{sender + "@lid", sender + "@s.whatsapp.net"} {
		if name := contactName(jid); name != nil && *name != "" {
			return *name
		}
	}
	rows, _ := messagesQuery(`
		SELECT name FROM chats
		WHERE jid IN (?, ?) AND name IS NOT NULL AND name != ''
		LIMIT 1`, scanString, sender+"@s.whatsapp.net", sender+"@lid")
	if len(rows) > 0 {
		return rows[0]
	}
	return sender
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// chatName is the stored chat name, unless the bridge only had the number for it; then the address book name or the JID.
func chatName(jid string, stored *string) string {
	user, _, _ := strings.Cut(jid, "@")
	if stored != nil && *stored != "" && !isDigits(*stored) && *stored != user {
		return *stored
	}
	if name := contactName(jid); name != nil && *name != "" {
		return *name
	}
	if stored != nil && *stored != "" {
		return *stored
	}
	return jid
}

func phoneOf(jid string) string {
	user, _, _ := strings.Cut(jid, "@")
	return user
}

func searchContacts(query string) ([]Contact, error) {
	pattern := "%" + query + "%"
	result, err := messagesQuery(`
		SELECT DISTINCT jid, name
		FROM chats
		WHERE (LOWER(name) LIKE LOWER(?) OR LOWER(jid) LIKE LOWER(?))
		  AND jid NOT LIKE '%@g.us'
		ORDER BY name, jid
		LIMIT 50`, func(rows *sql.Rows) (Contact, error) {
		var c Contact
		err := rows.Scan(&c.JID, &c.Name)
		c.PhoneNumber = phoneOf(c.JID)
		return c, err
	}, pattern, pattern)
	if err != nil {
		return nil, err
	}

	// A chat stored under its @lid has no name in `chats`: also search the synced address book.
	for _, contact := range searchAddressBook(query) {
		if !slices.ContainsFunc(result, func(c Contact) bool { return c.JID == contact.JID }) {
			result = append(result, contact)
		}
	}
	return result, nil
}

// searchAddressBook finds address book contacts synced by the WhatsApp session, with the @lid when the chat uses it.
func searchAddressBook(query string) []Contact {
	pattern := "%" + query + "%"
	return sessionQuery(`
		SELECT c.their_jid, `+contactNameSQL+`, m.lid
		FROM whatsmeow_contacts c
		LEFT JOIN whatsmeow_lid_map m ON m.pn = substr(c.their_jid, 1, instr(c.their_jid, '@') - 1)
		WHERE c.their_jid LIKE '%@s.whatsapp.net'
		  AND (c.full_name LIKE ? OR c.push_name LIKE ? OR c.business_name LIKE ? OR c.their_jid LIKE ?)
		LIMIT 50`, func(rows *sql.Rows) (Contact, error) {
		var jid string
		var name, lid sql.NullString
		err := rows.Scan(&jid, &name, &lid)
		c := Contact{PhoneNumber: phoneOf(jid), JID: jid}
		if name.Valid {
			c.Name = &name.String
		}
		if lid.Valid && lid.String != "" {
			c.JID = lid.String + "@lid"
		}
		return c, err
	}, pattern, pattern, pattern, pattern)
}

// expandJIDs returns each person JID with its counterpart (phone JID <-> @lid); groups pass as they are.
func expandJIDs(jids []string) []string {
	result := []string{}
	for _, jid := range jids {
		for _, candidate := range append([]string{jid}, counterparts(jid)...) {
			if !slices.Contains(result, candidate) {
				result = append(result, candidate)
			}
		}
	}
	return result
}
