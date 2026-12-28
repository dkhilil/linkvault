package migration

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/chat"
	"github.com/dkhilil/linkvault/apps/server/internal/js"
)

// The backup's chats are a LinkVault addition, which upstream Linkwarden
// ignores like any field it doesn't know. The summary's embedding is left
// out: it belongs to the embedding model of the server that made it, and
// the chat indexer embeds summaries that have none.

// backupChat is a ChatThread with its messages. The ids are the exported
// rows', which collectionId, summarizedThroughId and the messages' sources
// and recalled chats refer to.
type backupChat struct {
	ID                  int                 `json:"id"`
	Title               string              `json:"title"`
	Pinned              bool                `json:"pinned"`
	CollectionID        *int                `json:"collectionId"`
	Summary             string              `json:"summary"`
	SummarizedThroughID *int                `json:"summarizedThroughId"`
	CreatedAt           js.Time             `json:"createdAt"`
	UpdatedAt           js.Time             `json:"updatedAt"`
	Messages            []backupChatMessage `json:"messages"`
}

type backupChatMessage struct {
	ID        int                   `json:"id"`
	Role      string                `json:"role"`
	Content   string                `json:"content"`
	Sources   []chat.Source         `json:"sources"`
	Recalled  []chat.RecalledThread `json:"recalled"`
	Stopped   bool                  `json:"stopped"`
	CreatedAt js.Time               `json:"createdAt"`
}

// exportChats lists the user's chats by id, each with its messages by id.
func exportChats(ctx context.Context, q api.Querier, userID int) ([]backupChat, error) {
	rows, err := q.Query(ctx, `SELECT id, title, pinned, "collectionId", summary, "summarizedThroughId", "createdAt", "updatedAt"
		FROM "ChatThread" WHERE "userId" = $1 ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	chats, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backupChat, error) {
		c := backupChat{Messages: []backupChatMessage{}}
		err := row.Scan(&c.ID, &c.Title, &c.Pinned, &c.CollectionID, &c.Summary, &c.SummarizedThroughID, &c.CreatedAt, &c.UpdatedAt)
		return c, err
	})
	if err != nil || len(chats) == 0 {
		return []backupChat{}, err
	}
	ids := make([]int, len(chats))
	index := make(map[int]*backupChat, len(chats))
	for i := range chats {
		ids[i] = chats[i].ID
		index[ids[i]] = &chats[i]
	}

	rows, err = q.Query(ctx, `SELECT "threadId", id, role, content, sources, recalled, stopped, "createdAt"
		FROM "ChatMessage" WHERE "threadId" = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	type threadMessage struct {
		threadID int
		message  backupChatMessage
	}
	messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (threadMessage, error) {
		var tm threadMessage
		m := &tm.message
		err := row.Scan(&tm.threadID, &m.ID, &m.Role, &m.Content, &m.Sources, &m.Recalled, &m.Stopped, &m.CreatedAt)
		return tm, err
	})
	if err != nil {
		return nil, err
	}
	for _, tm := range messages {
		c := index[tm.threadID]
		c.Messages = append(c.Messages, tm.message)
	}
	return chats, nil
}

// importChats adds the backup's chats once its collections and links are
// in, pointing their collection, sources and recalled chats at the rows
// this import created. A reference to a row it didn't create is dropped
// rather than left pointing at whatever row has that id here. Like the
// links, the chats are added again by every import of the file.
func (h *Handler) importChats(ctx context.Context, userID int, data any, ids *ImportedIDs) error {
	v, _ := get(data, "chats")
	if v == undefined || v == nil {
		return nil // a Linkwarden backup, or one from before chats
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var chats []backupChat
	if err := json.Unmarshal(raw, &chats); err != nil {
		return err
	}

	// Every chat first, as a message may recall a chat listed after its own.
	threads := make(map[int]int, len(chats))
	for _, c := range chats {
		var collectionID *int
		if c.CollectionID != nil {
			if id, ok := ids.Collections[*c.CollectionID]; ok {
				collectionID = &id
			}
		}
		var id int
		if err := h.Pool.QueryRow(ctx, `INSERT INTO "ChatThread" ("userId", title, pinned, "collectionId", summary, "createdAt", "updatedAt")
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			userID, c.Title, c.Pinned, collectionID, c.Summary, c.CreatedAt, c.UpdatedAt).Scan(&id); err != nil {
			return err
		}
		threads[c.ID] = id
	}

	for _, c := range chats {
		threadID := threads[c.ID]
		err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
			// The summary covers the messages up to the last one it read.
			var through *int
			for _, m := range c.Messages {
				// An answer's text cites its sources by number, so a source
				// whose link wasn't imported stays, without the link (no link
				// has id 0): the chat shows it as deleted.
				sources := make([]chat.Source, len(m.Sources))
				for i, s := range m.Sources {
					s.LinkID, s.CollectionID = ids.Links[s.LinkID], ids.Collections[s.CollectionID]
					sources[i] = s
				}
				recalled := make([]chat.RecalledThread, 0, len(m.Recalled))
				for _, r := range m.Recalled {
					if id, ok := threads[r.ID]; ok {
						r.ID = id
						recalled = append(recalled, r)
					}
				}
				sourcesJSON, err := json.Marshal(sources)
				if err != nil {
					return err
				}
				recalledJSON, err := json.Marshal(recalled)
				if err != nil {
					return err
				}
				var id int
				if err := tx.QueryRow(ctx, `INSERT INTO "ChatMessage" ("threadId", role, content, sources, recalled, stopped, "createdAt")
					VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6, $7) RETURNING id`,
					threadID, m.Role, m.Content, string(sourcesJSON), string(recalledJSON), m.Stopped, m.CreatedAt).Scan(&id); err != nil {
					return err
				}
				if c.SummarizedThroughID != nil && m.ID <= *c.SummarizedThroughID {
					through = &id
				}
			}
			if through == nil {
				return nil
			}
			_, err := tx.Exec(ctx, `UPDATE "ChatThread" SET "summarizedThroughId" = $2 WHERE id = $1`, threadID, *through)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}
