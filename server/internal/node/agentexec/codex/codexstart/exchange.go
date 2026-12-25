package codexstart

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

// exchangeRequest is the newline-delimited JSON-RPC request frame the stdio
// App server expects. Field order is the wire key order the node historically
// wrote (id, method, params).
type exchangeRequest struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params"`
}

// Request writes one newline-delimited JSON-RPC request and scans replies until
// the response matching id arrives. Notifications and responses to other ids
// are skipped. On a matching reply it decodes a successful result into into (when
// non-nil) and returns the reply; the caller inspects IsError. A false matched
// result means the scanner ended before the answer; the caller classifies the
// cause through its context and scanner error.
func Request(w io.Writer, lines *bufio.Scanner, id int, method string, params, into any) (Reply, bool, error) {
	b, err := json.Marshal(exchangeRequest{ID: id, Method: method, Params: params})
	if err != nil {
		return Reply{}, false, err
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		return Reply{}, false, err
	}
	for lines.Scan() {
		reply, ok := ParseReply(lines.Bytes(), id)
		if !ok {
			continue
		}
		if !reply.IsError() && into != nil {
			if err := reply.DecodeResult(into); err != nil {
				return reply, true, fmt.Errorf("%s: invalid response: %w", method, err)
			}
		}
		return reply, true, nil
	}
	return Reply{}, false, nil
}
