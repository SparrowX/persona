package larkxdm

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// A missing list inherits. An explicit null is invalid and must not erase restrictions.
type ruleRows []json.RawMessage

func (rows *ruleRows) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("expected a guest rule list")
	}
	return json.Unmarshal(data, (*[]json.RawMessage)(rows))
}

type replyRule struct {
	Mode  string `json:"mode"`
	Allow string `json:"topic_allow"`
	Deny  string `json:"topic_deny"`
}

type senderRule struct {
	replyRule
	Sender   string   `json:"sender_id"`
	Plain    *bool    `json:"dm_plain"`
	Scope    string   `json:"group_scope"`
	Groups   []string `json:"groups"`
	Excluded []string `json:"excluded_groups"`
}

type groupRule struct {
	replyRule
	Chat    string   `json:"chat_id"`
	Senders []string `json:"allowed_senders"`
}

type guestRules struct {
	people map[string]senderRule
	rooms  map[string]groupRule
}

func validID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && utf8.RuneCountInString(id) <= 128
}

func validIDs(ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(ids) <= 32
}

var modes = []string{modeOff, modeShadow, modeConfirm, modeAuto}

func (r replyRule) valid() bool {
	return (r.Mode == "" || r.Mode == "inherit" || slices.Contains(modes, r.Mode)) && utf8.RuneCountInString(r.Allow) <= 2000 && utf8.RuneCountInString(r.Deny) <= 2000
}

// Reject the entire policy on ambiguous rows. Dropping a malformed restriction could enable auto replies.
func decodeRule(raw json.RawMessage, target any) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for name, value := range fields {
		if string(value) == "null" || strings.ToLower(name) != name || ((name == "mode" || name == "group_scope") && string(value) == `""`) {
			return false
		}
		// Object-list forms support scalar cells only. Normalize their tri-state and CSV controls.
		var text string
		if json.Unmarshal(value, &text) != nil {
			continue
		}
		switch name {
		case "dm_plain":
			if _, ok := target.(*senderRule); !ok {
				return false
			}
			switch text {
			case "inherit":
				delete(fields, name)
			case "true", "false":
				fields[name] = json.RawMessage(text)
			default:
				return false
			}
		case "groups", "excluded_groups", "allowed_senders":
			ids := []string{}
			if strings.TrimSpace(text) != "" {
				for _, id := range strings.Split(text, ",") {
					ids = append(ids, strings.TrimSpace(id))
				}
			}
			fields[name], _ = json.Marshal(ids)
		}
	}
	normalized, _ := json.Marshal(fields)
	d := json.NewDecoder(bytes.NewReader(normalized))
	d.DisallowUnknownFields()
	return d.Decode(target) == nil
}

func (r *guestRules) load(people, rooms []json.RawMessage) bool {
	if len(people) > 32 || len(rooms) > 32 {
		return false
	}
	r.people = map[string]senderRule{}
	r.rooms = map[string]groupRule{}
	for _, raw := range people {
		var row senderRule
		if !decodeRule(raw, &row) || !row.valid() || !validID(row.Sender) || r.people[row.Sender].Sender != "" ||
			!slices.Contains([]string{"", "inherit", "off", "allowlist", "all_except"}, row.Scope) || !validIDs(row.Groups) || !validIDs(row.Excluded) {
			return false
		}
		r.people[row.Sender] = row
	}
	for _, raw := range rooms {
		var row groupRule
		if !decodeRule(raw, &row) || !row.valid() || !validID(row.Chat) || r.rooms[row.Chat].Chat != "" || !validIDs(row.Senders) {
			return false
		}
		r.rooms[row.Chat] = row
	}
	return true
}

func (r guestRules) active() bool { return len(r.people)+len(r.rooms) > 0 }

// Resolve a private copy from the manager snapshot. Never accept a mode or policy from the event.
func (c config) resolve(sender, chat string, group bool) config {
	if !c.rules.active() || slices.Index(modes, c.mode) <= 0 {
		return c
	}
	p := &c.policy
	person := c.rules.people[sender]
	var room groupRule
	if group {
		room = c.rules.rooms[chat]
		if p.Scope == "off" || slices.Contains(p.Excluded, chat) || slices.Contains(person.Excluded, chat) ||
			(len(room.Senders) > 0 && !slices.Contains(room.Senders, sender)) {
			c.mode = modeOff
			return c
		}
		if person.Scope != "" && person.Scope != "inherit" {
			p.Scope, p.Groups = person.Scope, person.Groups
		}
	}
	if person.Plain != nil {
		p.Plain = *person.Plain
	}
	if slices.Contains(modes, person.Mode) {
		c.mode = person.Mode
	}
	if rank := slices.Index(modes, room.Mode); rank >= 0 && rank < slices.Index(modes, c.mode) {
		c.mode = room.Mode
	}
	if person.Sender != "" || room.Chat != "" {
		allow, deny := p.topics(sender)
		if deny != p.Deny && strings.TrimSpace(p.Deny) != "" {
			deny = p.Deny + "\n" + deny
		}
		for _, rule := range []replyRule{person.replyRule, room.replyRule} {
			if strings.TrimSpace(rule.Allow) != "" {
				allow = rule.Allow
			}
			if strings.TrimSpace(rule.Deny) != "" {
				deny = strings.TrimSpace(deny + "\n" + rule.Deny)
			}
		}
		p.Allow, p.Deny, p.Overrides = allow, deny, nil
	}
	return c
}
