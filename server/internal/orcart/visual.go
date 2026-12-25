package orcart

import (
	"context"
	"fmt"
	"time"
)

// An agent in an Orca chat shows an HTML page in its reply: it writes the page into the chat's own folder under Orca's
// profile and names the file in the reply (docs/integrations/orca.md "Inline visuals"). Only Orca reads that folder, by
// the chat and a bare file name, for a chat closed in Orca too. Learned from Orca 1.4.272 (readVisual) and 1.4.292
// (readVisualImage) and checked on 1.4.322.

// visualTimeout bounds one read of a page or a picture: a local file, a picture of some megabytes at most.
const visualTimeout = 10 * time.Second

// Visual is agentSession.readVisual: the page named file of chat sessionID. A page Orca does not give is an *Error with
// its reason as the code: not_found, too_large (Orca's limit is 512 KB), not_text, session_not_found…
func (c *Client) Visual(ctx context.Context, sessionID, file string) (string, error) {
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		HTML  string `json:"html"`
	}
	const method = "agentSession.readVisual"
	if err := c.Call(ctx, visualTimeout, method, map[string]any{"sessionId": sessionID, "file": file}, &res); err != nil {
		return "", err
	}
	if !res.OK {
		return "", &Error{Method: method, Code: res.Error}
	}
	return res.HTML, nil
}

// VisualImage is agentSession.readVisualImage: a picture of at most most bytes that a page of chat sessionID names as
// src. It is asked for as a shared copy, for which Orca reads the chat's own folder only and refuses any other path the
// page names (code denied).
func (c *Client) VisualImage(ctx context.Context, sessionID, src string, most int) (mime string, data []byte, err error) {
	var res struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		MimeType  string `json:"mimeType"`
		SizeBytes int    `json:"sizeBytes"`
		Base64    []byte `json:"base64"`
	}
	const method = "agentSession.readVisualImage"
	params := map[string]any{"sessionId": sessionID, "src": src, "sharedCopy": true, "maxBytes": most}
	if err := c.Call(ctx, visualTimeout, method, params, &res); err != nil {
		return "", nil, err
	}
	if !res.OK {
		return "", nil, &Error{Method: method, Code: res.Error}
	}
	if len(res.Base64) != res.SizeBytes {
		return "", nil, fmt.Errorf("orca %s: %d bytes of %d", method, len(res.Base64), res.SizeBytes)
	}
	return res.MimeType, res.Base64, nil
}
