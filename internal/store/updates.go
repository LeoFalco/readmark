package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MarkChatRead moves the chat's last_read forward to readAt, never back.
func (s *Store) MarkChatRead(ctx context.Context, tenantID uuid.UUID, chatJID string, readAt time.Time) error {
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			"UPDATE chats SET last_read = $2 WHERE jid = $1 AND (last_read IS NULL OR last_read < $2)", chatJID, readAt)
		return err
	})
}

// RenameChat sets the name of an existing chat.
func (s *Store) RenameChat(ctx context.Context, tenantID uuid.UUID, jid, name string) error {
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE chats SET name = $2 WHERE jid = $1", jid, name)
		return err
	})
}

// Author names who may change a message: its owner (FromMe) or the users it may be stored under
// (a contact is keyed by phone number or by LID).
type Author struct {
	FromMe bool
	Users  []string
}

// ApplyEdit replaces the text of a message, and ApplyRevoke empties a message deleted for everyone.
// Both change only a message by the same author, so someone else's edit or revoke (a group admin's
// delete included) is ignored. chats lists every JID the chat may be stored under. They report
// whether a message changed.
func (s *Store) ApplyEdit(ctx context.Context, tenantID uuid.UUID, chats []string, id string, by Author, content string, at time.Time) (bool, error) {
	return s.updateAuthored(ctx, tenantID, chats, id, by, "content = $5, edited_at = $6", content, at)
}

// ApplyRevoke: see ApplyEdit. The media keys go too, so the media can no longer be downloaded.
func (s *Store) ApplyRevoke(ctx context.Context, tenantID uuid.UUID, chats []string, id string, by Author, at time.Time) (bool, error) {
	return s.updateAuthored(ctx, tenantID, chats, id, by,
		"content = '', deleted_at = $5, url = NULL, media_key = NULL, file_sha256 = NULL, file_enc_sha256 = NULL, file_length = NULL", at)
}

func (s *Store) updateAuthored(ctx context.Context, tenantID uuid.UUID, chats []string, id string, by Author, set string, args ...any) (bool, error) {
	var changed bool
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		users := by.Users
		if users == nil {
			users = []string{}
		}
		tag, err := tx.Exec(ctx, "UPDATE messages SET "+set+` WHERE id = $1 AND deleted_at IS NULL AND chat_jid = ANY($2)
			AND ($3 AND is_from_me OR NOT $3 AND NOT is_from_me AND sender = ANY($4))`,
			append([]any{id, chats, by.FromMe, users}, args...)...)
		changed = tag.RowsAffected() > 0
		return err
	})
	return changed, err
}

// SetMediaURL replaces the download URL of a media message, after the phone uploaded it again.
func (s *Store) SetMediaURL(ctx context.Context, tenantID uuid.UUID, chatJID, id, url string) error {
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE messages SET url = $3 WHERE chat_jid = $1 AND id = $2", chatJID, id, url)
		return err
	})
}

// Poll is a poll sent through the hub.
type Poll struct {
	ID        string
	ChatJID   string
	Question  string
	Options   []string
	CreatedAt time.Time
}

// PollVote is a person's latest vote. Voter and VoterAlt are user parts of JIDs; nil Options means
// the vote was withdrawn.
type PollVote struct {
	PollID   string
	Voter    string
	VoterAlt string
	Options  []string
	VotedAt  time.Time
}

// StorePoll stores or replaces a sent poll.
func (s *Store) StorePoll(ctx context.Context, tenantID uuid.UUID, p Poll) error {
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO polls (tenant_id, id, chat_jid, question, options, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (tenant_id, id) DO UPDATE SET chat_jid = excluded.chat_jid, question = excluded.question,
				options = excluded.options, created_at = excluded.created_at`,
			tenantID, p.ID, p.ChatJID, p.Question, p.Options, p.CreatedAt)
		return err
	})
}

// GetPoll loads a poll by ID or, with an empty ID, the latest poll of chatJID.
func (s *Store) GetPoll(ctx context.Context, tenantID uuid.UUID, id, chatJID string) (Poll, error) {
	var p Poll
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, chat_jid, question, options, created_at FROM polls
			WHERE ($1 <> '' AND id = $1) OR ($1 = '' AND chat_jid = $2) ORDER BY created_at DESC LIMIT 1`,
			id, chatJID).Scan(&p.ID, &p.ChatJID, &p.Question, &p.Options, &p.CreatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Poll{}, ErrNotFound
	}
	return p, err
}

// StorePollVote keeps the newest vote of each voter. A vote for a poll the hub did not send is
// dropped, and so reports false.
func (s *Store) StorePollVote(ctx context.Context, tenantID uuid.UUID, v PollVote) (bool, error) {
	var stored bool
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO poll_votes (tenant_id, poll_id, voter, voter_alt, options, voted_at)
			SELECT $1, $2, $3, NULLIF($4, ''), $5, $6 WHERE EXISTS (SELECT 1 FROM polls WHERE id = $2)
			ON CONFLICT (tenant_id, poll_id, voter) DO UPDATE SET voter_alt = COALESCE(excluded.voter_alt, poll_votes.voter_alt),
				options = excluded.options, voted_at = excluded.voted_at
			WHERE excluded.voted_at >= poll_votes.voted_at`,
			tenantID, v.PollID, v.Voter, v.VoterAlt, v.Options, v.VotedAt)
		stored = tag.RowsAffected() > 0
		return err
	})
	return stored, err
}

// PollVotes lists the votes of a poll, the earliest first.
func (s *Store) PollVotes(ctx context.Context, tenantID uuid.UUID, pollID string) ([]PollVote, error) {
	votes := []PollVote{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT poll_id, voter, COALESCE(voter_alt, ''), options, voted_at FROM poll_votes
			WHERE poll_id = $1 ORDER BY voted_at, voter`, pollID)
		if err != nil {
			return err
		}
		votes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PollVote, error) {
			var v PollVote
			return v, row.Scan(&v.PollID, &v.Voter, &v.VoterAlt, &v.Options, &v.VotedAt)
		})
		return err
	})
	return votes, err
}
