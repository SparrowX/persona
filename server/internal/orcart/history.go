package orcart

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/orcart/journalwire"
)

// HistoryCursor is Orca's journal cursor. Its epoch prevents a cursor from an older journal incarnation being used.
type HistoryCursor struct {
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
}

// The journal's rows (journalwire): messages, tool calls, file changes and Orca's own notes; and why it cannot go on
// from a cursor.
type (
	JournalItem  = journalwire.JournalItem
	JournalBody  = journalwire.JournalBody
	JournalBlock = journalwire.JournalBlock
	JournalReset = journalwire.JournalReset
)

// HistoryPage is agentSession.history's journal page, with the older-page cursor encoded for Persona's HTTP API.
type HistoryPage struct {
	SessionID  string        `json:"sessionId"`
	Epoch      string        `json:"epoch"`
	Fence      int64         `json:"fence"`
	Working    bool          `json:"working"`
	Items      []JournalItem `json:"items"`
	HasOlder   bool          `json:"hasOlder"`
	HasNewer   bool          `json:"hasNewer"`
	NextCursor string        `json:"-"`
	// Live is the journal's newest sequence (its liveCursor, else the newest item's; 0 for an empty journal).
	Live int64 `json:"-"`
	// Next is where the next page of the same direction goes on from: the sequence an "after" page read up to, or the
	// oldest row of the others.
	Next int64 `json:"-"`
}

func encodeHistoryCursor(c HistoryCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeHistoryCursor(s string) (HistoryCursor, error) {
	var c HistoryCursor
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Epoch == "" || c.Sequence < 0 {
		return HistoryCursor{}, fmt.Errorf("orca history: invalid cursor")
	}
	return c, nil
}

// History reads agentSession.history. An empty cursor asks for the tail; a returned cursor asks for the page before it.
func (c *Client) History(ctx context.Context, sessionID, cursor string, limit int) (*HistoryPage, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("orca history: session id is required")
	}
	if limit == 0 {
		limit = 40
	}
	if limit < 1 || limit > 200 {
		return nil, fmt.Errorf("orca history: limit must be between 1 and 200")
	}
	if cursor == "" {
		return c.Journal(ctx, sessionID, "tail", nil, limit)
	}
	cur, err := decodeHistoryCursor(cursor)
	if err != nil {
		return nil, err
	}
	return c.Journal(ctx, sessionID, "before", &cur, limit)
}

type historyRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func historyErr(r *historyRefusal) error {
	if r != nil && r.Code != "" {
		return &Error{Method: "agentSession.history", Code: r.Code, Message: r.Message}
	}
	return fmt.Errorf("orca history: unavailable")
}

// Journal reads one page of agentSession.history: direction "tail" (the newest limit items, no cursor), "before" (the
// items before cursor) or "after" (the items written or revised after cursor, a catch-up; each as it is now, in its
// first place). limit is 1–200; Orca counts the rows of the chat's own agent by it, its subagents' come on top, and it
// gives fewer when they are long. A message Orca still holds is not among them yet (placed). The error of a cursor Orca
// cannot go on from is a JournalReset; one past the journal's end is refused too, so its newest rows are only in a "tail".
func (c *Client) Journal(ctx context.Context, sessionID, direction string, cursor *HistoryCursor, limit int) (*HistoryPage, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("orca history: session id is required")
	}
	if limit < 1 || limit > 200 {
		return nil, fmt.Errorf("orca history: limit must be between 1 and 200")
	}
	params := map[string]any{"sessionId": sessionID, "direction": direction, "limit": limit}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	var res struct {
		OK      bool            `json:"ok"`
		Refusal *historyRefusal `json:"refusal"`
		Reset   string          `json:"reset"`
		Page    struct {
			SessionID string        `json:"sessionId"`
			Epoch     string        `json:"epoch"`
			Fence     int64         `json:"fence"`
			Working   bool          `json:"working"`
			Items     []JournalItem `json:"items"`
			HasOlder  bool          `json:"hasOlder"`
			HasNewer  bool          `json:"hasNewer"`
			Window    struct {
				NextCursor *HistoryCursor `json:"nextCursor"`
			} `json:"window"`
			LiveCursor  *HistoryCursor  `json:"liveCursor"`
			Submissions json.RawMessage `json:"submissions"`
		} `json:"page"`
	}
	if err := c.Call(ctx, HistoryTimeout, "agentSession.history", params, &res); err != nil {
		return nil, err
	}
	if !res.OK {
		if res.Reset != "" {
			return nil, JournalReset(res.Reset)
		}
		return nil, historyErr(res.Refusal)
	}
	p := &HistoryPage{SessionID: res.Page.SessionID, Epoch: res.Page.Epoch, Fence: res.Page.Fence, Working: res.Page.Working,
		Items: res.Page.Items, HasOlder: res.Page.HasOlder, HasNewer: res.Page.HasNewer}
	if p.Items == nil {
		p.Items = []JournalItem{}
	}
	if next := res.Page.Window.NextCursor; next != nil {
		p.Next = next.Sequence
		if p.HasOlder {
			p.NextCursor = encodeHistoryCursor(*next)
		}
	}
	if lc := res.Page.LiveCursor; lc != nil && lc.Epoch == p.Epoch {
		p.Live = lc.Sequence
	}
	for _, it := range p.Items {
		p.Live = max(p.Live, it.Sequence)
	}
	p.Items = placed(p.Items, res.Page.Submissions)
	return p, nil
}

// JournalRow reads one row whole (agentSession.item, 1.4.272 and later): what a page cut (JournalItem.Shortened) is
// there. Nil when the journal has no such row any more.
func (c *Client) JournalRow(ctx context.Context, sessionID, itemID string) (*JournalItem, error) {
	if sessionID == "" || itemID == "" {
		return nil, fmt.Errorf("orca journal row: session and row ids are required")
	}
	var res struct {
		Item *JournalItem `json:"item"`
	}
	if err := c.Call(ctx, HistoryTimeout, "agentSession.item", map[string]any{"sessionId": sessionID, "itemId": itemID}, &res); err != nil {
		return nil, err
	}
	return res.Item, nil
}
