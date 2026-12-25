package hub

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/hub/jsoncut"
	"github.com/nwverse/persona/server/internal/hub/todoids"
)

// A merged list is written from one scan of each answer, byte for byte what decoding and encoding it again writes.
// json.Valid runs first, so the scan trusts the structure. Values encoding/json would rewrite are left to it; nothing
// is escaped by hand (a RawMessage's U+2028 is escaped even with SetEscapeHTML(false), docs/lessons/server.md).

// answerScan is an answer cut as writeDecoded reads it.
type answerScan struct {
	members []jsonMember  // the top level's members but the list, sorted by key
	items   []scannedItem // the list's items
}

// jsonMember is one member of an object: its key's bytes between the quotes, its value's.
type jsonMember struct {
	key, val []byte
	asIs     bool // the value is written as it is
}

// scannedItem is one item of a list and how it is written with its manager.
type scannedItem struct {
	raw   []byte
	shape itemShape
	id    []byte // the exact "id" string's bytes, or a todoids sentinel
}

type itemShape uint8

const (
	itemSlow  itemShape = iota // stampManager, then encoding/json
	itemAsIs                   // not an object: written as it is
	itemStamp                  // an object without "manager": written with it put first
)

// scanUse says what writeMerged does with an answer.
type scanUse uint8

const (
	scanMerge  scanUse = iota // merge its scan
	scanSkip                  // leave it out: not JSON, or not an object (null included)
	scanDecode                // only decoding reads it right: the whole merge goes to writeDecoded
)

// scanAnswer cuts body as writeDecoded reads it. It decodes (scanDecode) when a top-level key is escaped, outside
// printable ASCII, one of '<', '>', '&' or given twice (how a map keeps and sorts such keys is decoding's to say),
// and when the list is neither an array nor null.
func scanAnswer(body []byte, key string) (answerScan, scanUse) {
	var s answerScan
	if !json.Valid(body) {
		return s, scanSkip
	}
	i := jsoncut.WS(body, 0)
	if body[i] != '{' {
		return s, scanSkip
	}
	members, plain := scanTop(body, i, key, &s.items)
	if !plain {
		return answerScan{}, scanDecode
	}
	slices.SortFunc(members, func(x, y jsonMember) int { return bytes.Compare(x.key, y.key) })
	var list []byte
	for j, m := range members {
		if j > 0 && bytes.Equal(m.key, members[j-1].key) {
			return answerScan{}, scanDecode
		}
		if string(m.key) == key {
			list = m.val
		}
	}
	if list != nil {
		members = slices.DeleteFunc(members, func(m jsonMember) bool { return string(m.key) == key })
		if list[0] != '[' && string(list) != "null" {
			return answerScan{}, scanDecode
		}
	}
	s.members = members
	return s, scanMerge
}

// scanTop is jsonMembers for an answer's top level, with the list under key cut into its items as it is passed:
// jsonMembers walks a value to find its end, and the list is nearly all of an answer, so cutting it afterwards read
// the answer twice. The list's member keeps its bytes; its asIs is not read (scanAnswer takes it out).
func scanTop(b []byte, i int, key string, items *[]scannedItem) (members []jsonMember, plain bool) {
	members = make([]jsonMember, 0, 8)
	plain = true
	i = jsoncut.WS(b, i+1)
	if b[i] == '}' {
		return members, plain
	}
	for {
		ke, escaped, encodes := jsoncut.String(b, i)
		k := b[i+1 : ke-1]
		if escaped || encodes {
			plain = false
		}
		for _, c := range k {
			if c < 0x20 || c > 0x7e {
				plain = false
			}
		}
		if !plain {
			return nil, false // the answer is decoded: nothing more of it is cut
		}
		v := jsoncut.WS(b, jsoncut.WS(b, ke)+1) // after ':'
		var ve int
		var asIs bool
		if b[v] == '[' && string(k) == key {
			*items, ve = scanItems(b, v, (*items)[:0], key == "todos") // given twice: the answer is decoded, these unused
		} else {
			ve, asIs = jsoncut.Value(b, v)
		}
		members = append(members, jsonMember{key: k, val: b[v:ve], asIs: asIs})
		i = jsoncut.WS(b, ve)
		if b[i] == '}' {
			return members, plain
		}
		i = jsoncut.WS(b, i+1) // after ','
	}
}

// scanItems appends the items of the array at b[at] ('[') and returns where it ends. For todos it also reads ids
// while walking the same members, avoiding a second full scan of large notes and review values in noteTodoOwners.
func scanItems(b []byte, at int, out []scannedItem, todoIDs bool) ([]scannedItem, int) {
	i := jsoncut.WS(b, at+1)
	for b[i] != ']' {
		end, shape, id := scanItem(b, i, todoIDs)
		if len(out) == 0 { // room for items like the first; what follows the list is unknown here, so a modest bound
			out = slices.Grow(out, min((len(b)-at)/max(end-i, 64), 512))
		}
		out = append(out, scannedItem{raw: b[i:end], shape: shape, id: id})
		i = jsoncut.WS(b, end)
		if b[i] == ',' {
			i = jsoncut.WS(b, i+1)
		}
	}
	return out, i + 1
}

// scanItem is the end of the item at b[i] and its shape: an object is stamped unless a key is escaped (it may read
// "manager") or is "manager", or anything in it is not written as it is. When todoIDs, ids reads its top-level id.
func scanItem(b []byte, i int, todoIDs bool) (int, itemShape, []byte) {
	var id []byte
	if b[i] != '{' {
		end, asIs := jsoncut.Value(b, i)
		if todoIDs {
			id = todoids.NonObject(b[i])
		}
		if asIs {
			return end, itemAsIs, id
		}
		return end, itemSlow, id
	}
	shape := itemStamp
	seenID := false
	j := jsoncut.WS(b, i+1)
	if j != i+1 {
		shape = itemSlow
	}
	if b[j] == '}' {
		return j + 1, shape, id
	}
	for {
		ke, escaped, encodes := jsoncut.String(b, j)
		key := b[j+1 : ke-1]
		if escaped || encodes || string(key) == ManagerQuery {
			shape = itemSlow
		}
		if b[ke] != ':' {
			shape = itemSlow
		}
		v := jsoncut.WS(b, jsoncut.WS(b, ke)+1)
		if v != ke+1 {
			shape = itemSlow
		}
		ve, asIs := jsoncut.Value(b, v)
		if !asIs {
			shape = itemSlow
		}
		if todoIDs {
			id = todoids.Observe(key, b[v:ve], escaped || encodes, &seenID, id)
		}
		j = jsoncut.WS(b, ve)
		if j != ve {
			shape = itemSlow
		}
		if b[j] == '}' {
			return j + 1, shape, id
		}
		next := jsoncut.WS(b, j+1) // after ','
		if next != j+1 {
			shape = itemSlow
		}
		j = next
	}
}

// scannedAnswer is an answer's scan with how the merge uses it.
type scannedAnswer struct {
	s   answerScan
	use scanUse
}

// scannedTodoIDs are the ids of a todos list's items as scanItem read them, and whether that is all
// decodedTodoIDs would read: not when a top-level key could be the list or an item's id is ambiguous, and not for
// an answer that needs decoding.
func scannedTodoIDs(s answerScan, use scanUse) ([][]byte, bool) {
	switch use {
	case scanSkip: // no JSON object (null decodes to no todos, the rest do not decode)
		return nil, true
	case scanDecode:
		return nil, false
	}
	for _, m := range s.members { // the list's own key is out of them
		if bytes.EqualFold(m.key, []byte("todos")) {
			return nil, false
		}
	}
	ids := make([][]byte, 0, len(s.items))
	for _, it := range s.items {
		switch {
		case todoids.IsUnknown(it.id):
			return nil, false
		case todoids.IsNotDecodable(it.id):
			return nil, true
		default:
			ids = append(ids, it.id)
		}
	}
	return ids, true
}

// jsonMembers appends the members of the object at b[i] ('{') to out and returns where it ends. plain is false when a
// key is escaped, has a byte outside printable ASCII, or a '<', '>' or '&'.
func jsonMembers(b []byte, i int, out []jsonMember) (members []jsonMember, end int, plain bool) {
	plain = true
	i = jsoncut.WS(b, i+1)
	if b[i] == '}' {
		return out, i + 1, plain
	}
	for {
		ke, escaped, encodes := jsoncut.String(b, i)
		key := b[i+1 : ke-1]
		if escaped || encodes {
			plain = false
		}
		for _, c := range key {
			if c < 0x20 || c > 0x7e {
				plain = false
			}
		}
		v := jsoncut.WS(b, jsoncut.WS(b, ke)+1) // after ':'
		ve, asIs := jsoncut.Value(b, v)
		out = append(out, jsonMember{key: key, val: b[v:ve], asIs: asIs})
		i = jsoncut.WS(b, ve)
		if b[i] == '}' {
			return out, i + 1, plain
		}
		i = jsoncut.WS(b, i+1) // after ','
	}
}
