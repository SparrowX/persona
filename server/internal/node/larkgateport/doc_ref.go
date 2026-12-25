package larkgateport

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

const (
	maxGateDocRefBytes     = 512
	maxRawDocRefScanBytes  = 4096
	maxDocTokenBytes       = 128
	maxPostToolJSONObjects = 64
	maxPostToolDocCommands = 16
)

// DocWriteObservation is an immutable, zero-body summary of an observed CLI document write.
type DocWriteObservation struct {
	command string
	method  string
	path    string
	docRef  string
}

func (o DocWriteObservation) Command() string { return o.command }
func (o DocWriteObservation) Method() string  { return o.method }
func (o DocWriteObservation) Path() string    { return o.path }
func (o DocWriteObservation) DocRef() string  { return o.docRef }

type jsonString struct{ val string }

func (s *jsonString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '"' {
		return nil
	}
	var v string
	if json.Unmarshal(b, &v) == nil {
		s.val = v
	}
	return nil
}

type jsonOptionalInt struct {
	set bool
	val int
}

func (n *jsonOptionalInt) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	var v int
	if json.Unmarshal(b, &v) == nil {
		n.set = true
		n.val = v
	}
	return nil
}

type jsonOptionalBool struct {
	set bool
	val bool
}

func (flag *jsonOptionalBool) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	var v bool
	if json.Unmarshal(b, &v) == nil {
		flag.set = true
		flag.val = v
	}
	return nil
}

type jsonHasError struct{ flagged bool }

func (e *jsonHasError) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
		return nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if json.Unmarshal(trimmed, &s) == nil && strings.TrimSpace(s) != "" {
			e.flagged = true
		}
	case '{':
		if len(trimmed) >= 2 && trimmed[len(trimmed)-1] == '}' && len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) == 0 {
			return nil
		}
		e.flagged = true
	case '[':
		if len(trimmed) >= 2 && trimmed[len(trimmed)-1] == ']' && len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) == 0 {
			return nil
		}
		e.flagged = true
	default:
		var num float64
		if json.Unmarshal(trimmed, &num) == nil {
			e.flagged = num != 0
		} else {
			e.flagged = true
		}
	}
	return nil
}

type gateMsgFields struct {
	Snake jsonString `json:"message_id"`
	Camel jsonString `json:"messageId"`
}

type gateMsgEnvelope struct {
	Data gateMsgFields `json:"data"`
	gateMsgFields
}

// ExtractGateMessageRef extracts the first non-empty message id among data.message_id,
// data.messageId, message_id, and messageId from a JSON response body (or "" if invalid/absent).
func ExtractGateMessageRef(respBody []byte) string {
	var env gateMsgEnvelope
	if !decodeJSONObjectRelaxed(respBody, &env) {
		return ""
	}
	for _, cand := range []jsonString{env.Data.Snake, env.Data.Camel, env.Snake, env.Camel} {
		if strings.TrimSpace(cand.val) != "" {
			return proto.CleanMessageRef(cand.val)
		}
	}
	return ""
}

type gateDocNested struct {
	DocumentToken jsonString `json:"document_id"`
}

type gateDocData struct {
	Document      gateDocNested `json:"document"`
	DocumentToken jsonString    `json:"document_id"`
	DocToken      jsonString    `json:"doc_token"`
	URL           jsonString    `json:"url"`
}

type gateDocRespEnvelope struct {
	Code          jsonOptionalInt  `json:"code"`
	Ok            jsonOptionalBool `json:"ok"`
	Success       jsonOptionalBool `json:"success"`
	ErrFlag       jsonHasError     `json:"error"`
	Data          gateDocData      `json:"data"`
	DocumentToken jsonString       `json:"document_id"`
	DocToken      jsonString       `json:"doc_token"`
	URL           jsonString       `json:"url"`
}

func (env gateDocRespEnvelope) hasFailure() bool {
	return (env.Code.set && env.Code.val != 0) ||
		(env.Ok.set && !env.Ok.val) ||
		(env.Success.set && !env.Success.val) ||
		env.ErrFlag.flagged
}

func (env gateDocRespEnvelope) docRef() string {
	for _, cand := range []jsonString{
		env.Data.Document.DocumentToken,
		env.Data.DocumentToken,
		env.Data.DocToken,
	} {
		if ref := sanitizeDocRefTokenOrURL(cand.val); ref != "" {
			return ref
		}
	}
	if ref := sanitizeDocURL(env.Data.URL.val); ref != "" {
		return ref
	}
	for _, cand := range []jsonString{env.DocumentToken, env.DocToken} {
		if ref := sanitizeDocRefTokenOrURL(cand.val); ref != "" {
			return ref
		}
	}
	return sanitizeDocURL(env.URL.val)
}

type gateDocReqEnvelope struct {
	URL           jsonString `json:"url"`
	DocToken      jsonString `json:"doc_token"`
	DocumentToken jsonString `json:"document_id"`
	DocURL        jsonString `json:"doc_url"`
	FileToken     jsonString `json:"file_token"`
	FileFormat    jsonString `json:"file_type"`
}

// ExtractGateDocRef extracts a sanitized document reference (URL with query/fragment stripped, or
// clean document token) strictly for document-like write routes (open-apis/docx/, open-apis/doc/,
// docx/, docs/, documents/). It performs zero IO and never returns raw document body text.
func ExtractGateDocRef(routePath string, reqBody, respBody []byte) string {
	if !isDocumentWriteRoute(routePath) || isDocumentConvertUtilityRoute(routePath) {
		return ""
	}
	ref, failed := extractDocRefFromRespJSON(respBody)
	if failed {
		return ""
	}
	if ref != "" {
		return ref
	}
	if ref := extractDocRefFromReqJSON(reqBody); ref != "" {
		return ref
	}
	return extractDocRefFromRoutePath(routePath)
}

func extractDocRefFromRespJSON(respBody []byte) (ref string, failed bool) {
	var env gateDocRespEnvelope
	if !decodeJSONObjectRelaxed(respBody, &env) {
		return "", false
	}
	if env.hasFailure() {
		return "", true
	}
	return env.docRef(), false
}

func extractDocRefFromReqJSON(reqBody []byte) string {
	var env gateDocReqEnvelope
	if !decodeJSONObjectRelaxed(reqBody, &env) {
		return ""
	}
	if ref := sanitizeDocURL(env.URL.val); ref != "" {
		return ref
	}
	for _, cand := range []jsonString{env.DocToken, env.DocumentToken} {
		if ref := sanitizeDocRefTokenOrURL(cand.val); ref != "" {
			return ref
		}
	}
	if ref := sanitizeDocURL(env.DocURL.val); ref != "" {
		return ref
	}
	var prefix string
	switch strings.ToLower(strings.TrimSpace(env.FileFormat.val)) {
	case "doc":
		prefix = "feishu:docs/"
	case "docx":
		prefix = "feishu:docx/"
	case "wiki":
		prefix = "feishu:wiki/"
	}
	if prefix != "" {
		return normalizeTypedFileToken(env.FileToken.val, prefix)
	}
	return ""
}

func normalizeTypedFileToken(raw, prefix string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxRawDocRefScanBytes || !utf8.ValidString(s) || hasControlOrSpace(s) {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "feishu:") {
		return sanitizeDocRefTokenOrURL(s)
	}
	if kind, rest, ok := strings.Cut(s, "/"); ok {
		switch strings.ToLower(kind) {
		case "docs", "docx", "wiki":
			if tok := cleanDocPathToken(rest); tok != "" {
				return "feishu:" + strings.ToLower(kind) + "/" + tok
			}
			return ""
		}
		return ""
	}
	if tok := cleanDocPathToken(s); tok != "" && len(prefix)+len(tok) <= maxGateDocRefBytes {
		return prefix + tok
	}
	return ""
}

func isDocumentWriteRoute(routePath string) bool {
	segs, ok := parseSafeRouteSegments(routePath)
	if !ok {
		return false
	}
	first := strings.ToLower(segs[0])
	switch first {
	case "open-apis":
		return len(segs) >= 2 && (strings.EqualFold(segs[1], "docx") || strings.EqualFold(segs[1], "doc"))
	case "docx", "docs", "documents":
		return true
	}
	return false
}

func isDocumentConvertUtilityRoute(routePath string) bool {
	segs, ok := parseSafeRouteSegments(routePath)
	if !ok {
		return true
	}
	if len(segs) >= 6 && strings.EqualFold(segs[0], "open-apis") &&
		(strings.EqualFold(segs[1], "docx") || strings.EqualFold(segs[1], "doc")) &&
		strings.EqualFold(segs[3], "documents") &&
		strings.EqualFold(segs[4], "blocks") &&
		strings.EqualFold(segs[5], "convert") {
		return true
	}
	if len(segs) >= 4 && strings.EqualFold(segs[0], "open-apis") &&
		(strings.EqualFold(segs[1], "docx") || strings.EqualFold(segs[1], "doc")) &&
		strings.EqualFold(segs[3], "convert") {
		return true
	}
	return false
}

func extractDocRefFromRoutePath(routePath string) string {
	segs, ok := parseSafeRouteSegments(routePath)
	if !ok || len(segs) < 2 {
		return ""
	}
	if strings.EqualFold(segs[0], "open-apis") && len(segs) >= 3 {
		if strings.EqualFold(segs[1], "docx") {
			for i := 2; i < len(segs); i++ {
				if strings.EqualFold(segs[i], "documents") {
					if i+1 < len(segs) {
						return cleanDocPathToken(segs[i+1])
					}
					return ""
				}
			}
			return ""
		}
		if strings.EqualFold(segs[1], "doc") {
			for i := 2; i < len(segs); i++ {
				if strings.EqualFold(segs[i], "documents") {
					if i+1 < len(segs) {
						return cleanDocPathToken(segs[i+1])
					}
					return ""
				}
			}
			if len(segs) >= 4 {
				return cleanDocPathToken(segs[3])
			}
			return ""
		}
		return ""
	}
	first := strings.ToLower(segs[0])
	if first == "docx" || first == "docs" || first == "documents" {
		return cleanDocPathToken(segs[1])
	}
	return ""
}

func parseSafeRouteSegments(rawPath string) ([]string, bool) {
	if rawPath == "" || !utf8.ValidString(rawPath) || strings.ContainsAny(rawPath, "#\\") {
		return nil, false
	}
	for _, r := range rawPath {
		if unicode.IsControl(r) {
			return nil, false
		}
	}
	beforeQuery, _, _ := strings.Cut(rawPath, "?")
	if hasControlOrSpace(beforeQuery) {
		return nil, false
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(beforeQuery, "/"), "/")
	if trimmed == "" {
		return nil, false
	}
	rawSegs := strings.Split(trimmed, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, rawSeg := range rawSegs {
		if rawSeg == "" || rawSeg == "." || rawSeg == ".." {
			return nil, false
		}
		unesc, err := url.PathUnescape(rawSeg)
		if err != nil || unesc == "" || unesc == "." || unesc == ".." || strings.ContainsAny(unesc, "/\\") {
			return nil, false
		}
		for _, r := range unesc {
			if unicode.IsControl(r) {
				return nil, false
			}
		}
		segs = append(segs, unesc)
	}
	return segs, true
}

func cleanDocPathToken(raw string) string {
	if isReservedDocSegment(raw) {
		return ""
	}
	return cleanGateDocToken(raw)
}

func sanitizeDocRefTokenOrURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxRawDocRefScanBytes || !utf8.ValidString(s) || hasControlOrSpace(s) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "http://") || strings.HasPrefix(strings.ToLower(s), "https://") {
		return sanitizeDocURL(s)
	}
	if strings.HasPrefix(strings.ToLower(s), "feishu:") {
		rest := s[len("feishu:"):]
		kind, tok, ok := strings.Cut(rest, "/")
		kind = strings.ToLower(kind)
		if ok && (kind == "docx" || kind == "docs" || kind == "wiki") {
			if clean := cleanDocPathToken(tok); clean != "" && len("feishu:")+len(kind)+1+len(clean) <= maxGateDocRefBytes {
				return "feishu:" + kind + "/" + clean
			}
		}
		return ""
	}
	return cleanDocPathToken(s)
}

func sanitizeDocURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxRawDocRefScanBytes || !utf8.ValidString(s) || hasControlOrSpace(s) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	u.Scheme = scheme
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	out := u.String()
	if len(out) > maxGateDocRefBytes || hasControlOrSpace(out) {
		return ""
	}
	return out
}

func cleanGateDocToken(raw string) string {
	if raw == "" || len(raw) > maxDocTokenBytes || len(raw) > maxGateDocRefBytes {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return ""
		}
	}
	return raw
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func isReservedDocSegment(seg string) bool {
	switch strings.ToLower(strings.TrimSpace(seg)) {
	case "_", "v1", "v2", "v3", "v4",
		"space", "spaces", "settings", "blocks", "create", "documents",
		"convert", "nodes", "get_node", "edit", "new", "list", "search",
		"batch_update", "content", "meta", "raw_content",
		"comments", "comment", "replies", "reply", "resolve", "share", "password", "table", "update",
		"export", "import", "permissions", "copy", "move", "download":
		return true
	}
	return false
}

func decodeJSONObjectRelaxed(raw []byte, dst any) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return false
	}
	_ = json.Unmarshal(trimmed, dst)
	return true
}

// --- PostToolUse observe-only CLI document write observer (zero IO) ---

type postToolBashInput struct {
	Command jsonString `json:"command"`
	Cmd     jsonString `json:"cmd"`
}

type postToolBashResponse struct {
	ExitCode        jsonOptionalInt  `json:"exit_code"`
	ExitCodeCamel   jsonOptionalInt  `json:"exitCode"`
	ReturnCode      jsonOptionalInt  `json:"returnCode"`
	ReturnCodeSnake jsonOptionalInt  `json:"return_code"`
	Code            jsonOptionalInt  `json:"code"`
	Interrupted     jsonOptionalBool `json:"interrupted"`
	Failed          jsonOptionalBool `json:"is_error"`
	FailedCamel     jsonOptionalBool `json:"isError"`
	Ok              jsonOptionalBool `json:"ok"`
	Success         jsonOptionalBool `json:"success"`
	Stdout          jsonString       `json:"stdout"`
	Output          jsonString       `json:"output"`
	Content         jsonString       `json:"content"`
	ErrFlag         jsonHasError     `json:"error"`
}

// ObservePostToolDocWrite inspects a PostToolUse shell tool invocation for a succeeded
// `lark-cli docs +create` or `lark-cli docs +update` call and returns its first sanitized document
// reference. It never opens or reads any local file (such as `--content @path`), skips failures
// and `--dry-run`, and returns false when no document reference can be extracted.
func ObservePostToolDocWrite(toolName string, toolInput, toolResponse []byte) (DocWriteObservation, bool) {
	obs, _ := observePostToolDocWrites(toolName, toolInput, toolResponse)
	if len(obs) == 0 {
		return DocWriteObservation{}, false
	}
	return obs[0], true
}

// PostToolDocWriteEvent builds an observe-only proto.LarkSent event for the first succeeded
// `lark-cli docs +create/+update` command in a PostToolUse invocation.
func PostToolDocWriteEvent(toolName string, toolInput, toolResponse []byte, sessionID string) (sent proto.LarkSent, ok, missingRef bool) {
	events, noRef := PostToolDocWriteEvents(toolName, toolInput, toolResponse, sessionID)
	if len(events) == 0 {
		return proto.LarkSent{}, false, noRef
	}
	return events[0], true, false
}

// PostToolDocWriteEvents builds observe-only proto.LarkSent events for all succeeded, deduplicated
// `lark-cli docs +create/+update` commands in a PostToolUse invocation (capped at
// maxPostToolDocCommands). missingRef is true when at least one matched command had no extractable
// document reference.
func PostToolDocWriteEvents(toolName string, toolInput, toolResponse []byte, sessionID string) (events []proto.LarkSent, missingRef bool) {
	obs, noRef := observePostToolDocWrites(toolName, toolInput, toolResponse)
	if len(obs) == 0 {
		return nil, noRef
	}
	sid := strings.TrimSpace(sessionID)
	events = make([]proto.LarkSent, 0, len(obs))
	for _, o := range obs {
		events = append(events, proto.LarkSent{
			Command:    o.command,
			Method:     o.method,
			Path:       o.path,
			SessionID:  sid,
			DocRef:     o.docRef,
			LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughObserve},
		})
	}
	return events, noRef
}

// PostToolLarkWriteEvents builds observe-only anonymous proto.LarkSent events for all succeeded
// direct `lark-cli` write commands in a PostToolUse invocation:
//   - docs +create, docs +update, docs +block-replace (+block_replace) — emitted even when no
//     doc_ref can be extracted (with missingDocRef=true) so bypasses never evaporate from audit;
//   - im +messages-send, im +messages-reply, im +messages-edit, im messages create|patch|forward;
//   - api POST|PUT|PATCH /open-apis/docx|doc/... (excluding convert/comments/read utilities) and
//     /open-apis/im/<ver>/messages, PUT|PATCH .../messages/<id>, or .../reply|replies (excluding
//     reactions/read_users).
//
// Text and MessageRef are always empty (zero raw content, secrets, or chat/user/message IDs).
// Optional valid PERSONA_OUTBOUND_ACTION_ID=obe_<32hex> env assignments are attached as OutboundActionID.
func PostToolLarkWriteEvents(toolName string, toolInput, toolResponse []byte, sessionID string) (events []proto.LarkSent, missingDocRef bool) {
	if !isShellExecTool(toolName) || !bytes.Contains(toolInput, []byte("lark-cli")) {
		return nil, false
	}
	var in postToolBashInput
	if !decodeJSONObjectRelaxed(toolInput, &in) {
		return nil, false
	}
	cmd := strings.TrimSpace(in.Command.val)
	if cmd == "" {
		cmd = strings.TrimSpace(in.Cmd.val)
	}
	if cmd == "" || !strings.Contains(cmd, "lark-cli") {
		return nil, false
	}
	matches := findLarkCLIWrites(cmd)
	if len(matches) == 0 {
		return nil, false
	}
	respRef, failed := inspectPostToolResponse(toolResponse)
	if failed {
		return nil, false
	}
	docMatchCount := 0
	for _, m := range matches {
		if m.isDoc {
			docMatchCount++
		}
	}
	sid := strings.TrimSpace(sessionID)
	seen := make(map[string]struct{}, len(matches))
	events = make([]proto.LarkSent, 0, min(len(matches), maxPostToolDocCommands))
	for _, m := range matches {
		var ref string
		if m.isDoc {
			ref = sanitizeDocRefTokenOrURL(m.flagDoc)
			if isOpaqueLarkEntitySegment(ref) {
				ref = ""
			}
			// Only borrow a single response ref when unambiguous (one matched doc command).
			if ref == "" && docMatchCount == 1 {
				ref = respRef
			}
			if ref == "" {
				missingDocRef = true
			} else {
				key := m.method + "\x00" + m.path + "\x00" + ref + "\x00" + string(m.actionID)
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
			}
		}
		events = append(events, proto.LarkSent{
			Command:          "lark-cli",
			Method:           m.method,
			Path:             m.path,
			SessionID:        sid,
			DocRef:           ref,
			OutboundActionID: m.actionID,
			LetThrough:       proto.LarkLetThrough{Kind: proto.LarkThroughObserve},
		})
		if len(events) >= maxPostToolDocCommands {
			break
		}
	}
	return events, missingDocRef
}

const maxShellScriptRecursionDepth = 2

type decodedWord struct {
	val          string
	dynamic      bool
	staticPrefix string
}

type matchedCLIWrite struct {
	method   string
	path     string
	flagDoc  string
	isDoc    bool
	actionID proto.OutboundActionID
}

func findLarkCLIWrites(cmd string) []matchedCLIWrite {
	return findLarkCLIWritesDepth(cmd, "", 0)
}

type shellActionEnv struct {
	exported   proto.OutboundActionID
	shell      proto.OutboundActionID
	isExported bool
}

func findLarkCLIWritesDepth(cmd string, inheritedActionID proto.OutboundActionID, depth int) []matchedCLIWrite {
	var out []matchedCLIWrite
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err == nil && tree != nil {
		env := shellActionEnv{
			exported:   inheritedActionID,
			shell:      inheritedActionID,
			isExported: inheritedActionID != "",
		}
		_, _ = walkLarkCLIWrites(tree, env, depth, &out)
		return out
	}
	activeActionID := inheritedActionID
	for _, chunk := range splitBasicShellCommands(cmd) {
		if len(out) >= maxPostToolDocCommands*2 {
			break
		}
		words := make([]decodedWord, len(chunk))
		for i, s := range chunk {
			if idx := strings.IndexByte(s, '$'); idx >= 0 {
				words[i] = decodedWord{val: s, dynamic: true, staticPrefix: s[:idx]}
			} else {
				words[i] = decodedWord{val: s, staticPrefix: s}
			}
		}
		stripped, effActionID := stripCommandWrappersWithActionID(words, activeActionID)
		if len(stripped) > 0 {
			if m, matched := matchLarkCLIWriteDecoded(stripped, effActionID); matched {
				out = append(out, m)
				continue
			}
			if depth < maxShellScriptRecursionDepth {
				if subScript, ok := extractSubshellScript(stripped); ok && strings.Contains(subScript, "lark-cli") {
					sub := findLarkCLIWritesDepth(subScript, effActionID, depth+1)
					for _, m := range sub {
						if len(out) >= maxPostToolDocCommands*2 {
							break
						}
						out = append(out, m)
					}
					activeActionID = ""
					continue
				}
			}
		}
		// Fail closed in the unparsed fallback: never carry inheritedActionID across any
		// non-matching chunk (which could be unset, export -n, declare, or conditional logic).
		activeActionID = ""
	}
	return out
}

const maxLoopDryRunDepth = 4

type loopEnvTracker struct {
	breakEnv shellActionEnv
	contEnv  shellActionEnv
}

func meetShellActionEnv(a, b shellActionEnv) shellActionEnv {
	var out shellActionEnv
	if a.exported != "" && a.exported == b.exported {
		out.exported = a.exported
	}
	if a.shell != "" && a.shell == b.shell {
		out.shell = a.shell
	}
	out.isExported = a.isExported && b.isExported
	return out
}

func walkStmtListWithLoops(stmts []*syntax.Stmt, envIn shellActionEnv, depth int, out *[]matchedCLIWrite, dryDepth int, loops []*loopEnvTracker) (shellActionEnv, shellActionEnv) {
	if len(stmts) == 0 {
		return envIn, envIn
	}
	cur := envIn
	var lastTrue, lastFalse shellActionEnv
	for i, stmt := range stmts {
		lastTrue, lastFalse = walkLarkCLIWritesWithLoops(stmt, cur, depth, out, dryDepth, loops)
		if i+1 < len(stmts) {
			cur = meetShellActionEnv(lastTrue, lastFalse)
		}
	}
	return lastTrue, lastFalse
}

func walkStmtRedirs(redirs []*syntax.Redirect, env shellActionEnv, depth int, out *[]matchedCLIWrite) {
	if out == nil {
		return
	}
	for _, r := range redirs {
		if r == nil {
			continue
		}
		if r.Word != nil {
			walkWordCmdSubsts(r.Word, env, depth, out)
		}
		if r.Hdoc != nil {
			walkWordCmdSubsts(r.Hdoc, env, depth, out)
		}
	}
}

// walkLarkCLIWrites traverses a parsed shell AST with branch-sensitive must-export / may-kill
// dataflow tracking. It returns (outTrue, outFalse): the environments guaranteed to hold if node
// finishes with exit status 0 (truthy) vs non-zero (falsy). Sequential statements after node join
// both outcomes via meetShellActionEnv so conditional exports (&&, ||, if, while, for, case) never
// leak to subsequent statements while conditional unsets and loop-carried kills fail closed.
func walkLarkCLIWrites(node syntax.Node, envIn shellActionEnv, depth int, out *[]matchedCLIWrite) (shellActionEnv, shellActionEnv) {
	return walkLarkCLIWritesWithLoops(node, envIn, depth, out, 0, nil)
}

func walkLarkCLIWritesWithLoops(node syntax.Node, envIn shellActionEnv, depth int, out *[]matchedCLIWrite, dryDepth int, loops []*loopEnvTracker) (shellActionEnv, shellActionEnv) {
	if node == nil || (out != nil && len(*out) >= maxPostToolDocCommands*2) {
		return envIn, envIn
	}
	switch n := node.(type) {
	case *syntax.File:
		return walkStmtListWithLoops(n.Stmts, envIn, depth, out, dryDepth, loops)
	case *syntax.Stmt:
		if n.Background || n.Coprocess {
			walkStmtRedirs(n.Redirs, envIn, depth, out)
			if n.Cmd != nil {
				_, _ = walkLarkCLIWritesWithLoops(n.Cmd, envIn, depth, out, dryDepth, nil)
			}
			return envIn, envIn
		}
		walkStmtRedirs(n.Redirs, envIn, depth, out)
		outTrue, outFalse := envIn, envIn
		if n.Cmd != nil {
			outTrue, outFalse = walkLarkCLIWritesWithLoops(n.Cmd, envIn, depth, out, dryDepth, loops)
		}
		if len(n.Redirs) > 0 {
			// A failed redirection aborts the statement before it can establish a new export,
			// while a successful statement may still unset an existing one.
			outTrue = meetShellActionEnv(envIn, outTrue)
			outFalse = meetShellActionEnv(envIn, outFalse)
		}
		if n.Negated {
			return outFalse, outTrue
		}
		return outTrue, outFalse
	case *syntax.BinaryCmd:
		switch n.Op {
		case syntax.Pipe, syntax.PipeAll:
			_, _ = walkLarkCLIWritesWithLoops(n.X, envIn, depth, out, dryDepth, nil)
			rTrue, rFalse := walkLarkCLIWritesWithLoops(n.Y, envIn, depth, out, dryDepth, nil)
			// Exports inside a pipeline subshell never leak out, while a lastpipe unset fails closed.
			after := meetShellActionEnv(envIn, meetShellActionEnv(rTrue, rFalse))
			return after, after
		case syntax.AndStmt:
			xTrue, xFalse := walkLarkCLIWritesWithLoops(n.X, envIn, depth, out, dryDepth, loops)
			yTrue, yFalse := walkLarkCLIWritesWithLoops(n.Y, xTrue, depth, out, dryDepth, loops)
			return yTrue, meetShellActionEnv(xFalse, yFalse)
		case syntax.OrStmt:
			xTrue, xFalse := walkLarkCLIWritesWithLoops(n.X, envIn, depth, out, dryDepth, loops)
			yTrue, yFalse := walkLarkCLIWritesWithLoops(n.Y, xFalse, depth, out, dryDepth, loops)
			return meetShellActionEnv(xTrue, yTrue), yFalse
		default:
			xTrue, xFalse := walkLarkCLIWritesWithLoops(n.X, envIn, depth, out, dryDepth, loops)
			yTrue, yFalse := walkLarkCLIWritesWithLoops(n.Y, meetShellActionEnv(xTrue, xFalse), depth, out, dryDepth, loops)
			after := meetShellActionEnv(meetShellActionEnv(xTrue, xFalse), meetShellActionEnv(yTrue, yFalse))
			return after, after
		}
	case *syntax.Subshell:
		_, _ = walkStmtListWithLoops(n.Stmts, envIn, depth, out, dryDepth, nil)
		return envIn, envIn
	case *syntax.Block:
		return walkStmtListWithLoops(n.Stmts, envIn, depth, out, dryDepth, loops)
	case *syntax.IfClause:
		if len(n.Cond) == 0 {
			return walkStmtListWithLoops(n.Then, envIn, depth, out, dryDepth, loops)
		}
		condTrue, condFalse := walkStmtListWithLoops(n.Cond, envIn, depth, out, dryDepth, loops)
		thenTrue, thenFalse := walkStmtListWithLoops(n.Then, condTrue, depth, out, dryDepth, loops)
		if n.Else != nil {
			elseTrue, elseFalse := walkLarkCLIWritesWithLoops(n.Else, condFalse, depth, out, dryDepth, loops)
			return meetShellActionEnv(thenTrue, elseTrue), meetShellActionEnv(thenFalse, elseFalse)
		}
		return meetShellActionEnv(thenTrue, condFalse), meetShellActionEnv(thenFalse, condFalse)
	case *syntax.WhileClause:
		// Compute back-edge fixed-point so loop-carried kills (unset/overwrite on iteration 1)
		// propagate into iteration 2+ of Cond and Do. Lattice height <= 3 so <= 3 iterations suffice.
		loopHead := envIn
		if loopHead != (shellActionEnv{}) {
			if dryDepth < maxLoopDryRunDepth {
				for range 3 {
					cTrue, cFalse := walkStmtListWithLoops(n.Cond, loopHead, depth, nil, dryDepth+1, loops)
					dIn := cTrue
					if n.Until {
						dIn = cFalse
					}
					tr := loopEnvTracker{breakEnv: dIn, contEnv: dIn}
					dTrue, dFalse := walkStmtListWithLoops(n.Do, dIn, depth, nil, dryDepth+1, []*loopEnvTracker{&tr})
					backEnv := meetShellActionEnv(meetShellActionEnv(dTrue, dFalse), tr.contEnv)
					nextHead := meetShellActionEnv(loopHead, backEnv)
					if nextHead == loopHead {
						break
					}
					loopHead = nextHead
					if loopHead == (shellActionEnv{}) {
						break
					}
				}
			} else {
				loopHead = shellActionEnv{}
			}
		}
		condTrue, condFalse := walkStmtListWithLoops(n.Cond, loopHead, depth, out, dryDepth, loops)
		doIn, exitEnv := condTrue, condFalse
		if n.Until {
			doIn, exitEnv = condFalse, condTrue
		}
		tr := loopEnvTracker{breakEnv: doIn, contEnv: doIn}
		doTrue, doFalse := walkStmtListWithLoops(n.Do, doIn, depth, out, dryDepth, append(loops, &tr))
		// Merge doIn, exitEnv, normal body completion, and any early break state so break never
		// leaks a trailing conditional export outside the loop or hides an earlier unset.
		after := meetShellActionEnv(doIn, meetShellActionEnv(exitEnv, meetShellActionEnv(meetShellActionEnv(doTrue, doFalse), tr.breakEnv)))
		return after, after
	case *syntax.ForClause:
		loopVarKills := false
		switch loop := n.Loop.(type) {
		case *syntax.WordIter:
			if out != nil {
				for _, item := range loop.Items {
					walkWordCmdSubsts(item, envIn, depth, out)
				}
			}
			if loop.Name != nil && loop.Name.Value == "PERSONA_OUTBOUND_ACTION_ID" {
				loopVarKills = true
			}
		case *syntax.CStyleLoop:
			if out != nil {
				walkSubtreeSubsts(loop.Init, envIn, depth, out)
				walkSubtreeSubsts(loop.Cond, envIn, depth, out)
				walkSubtreeSubsts(loop.Post, envIn, depth, out)
			}
			if arithmMutatesActionID(loop.Init) || arithmMutatesActionID(loop.Cond) || arithmMutatesActionID(loop.Post) {
				loopVarKills = true
			}
		default:
			if out != nil && n.Loop != nil {
				walkSubtreeSubsts(n.Loop, envIn, depth, out)
			}
		}
		doStart := envIn
		if loopVarKills {
			doStart.shell = ""
			if doStart.isExported {
				doStart.exported = ""
			}
		}
		loopHead := doStart
		if loopHead != (shellActionEnv{}) {
			if dryDepth < maxLoopDryRunDepth {
				for range 3 {
					tr := loopEnvTracker{breakEnv: loopHead, contEnv: loopHead}
					dTrue, dFalse := walkStmtListWithLoops(n.Do, loopHead, depth, nil, dryDepth+1, []*loopEnvTracker{&tr})
					backEnv := meetShellActionEnv(meetShellActionEnv(dTrue, dFalse), tr.contEnv)
					nextHead := meetShellActionEnv(loopHead, backEnv)
					if nextHead == loopHead {
						break
					}
					loopHead = nextHead
					if loopHead == (shellActionEnv{}) {
						break
					}
				}
			} else {
				loopHead = shellActionEnv{}
			}
		}
		tr := loopEnvTracker{breakEnv: loopHead, contEnv: loopHead}
		doTrue, doFalse := walkStmtListWithLoops(n.Do, loopHead, depth, out, dryDepth, append(loops, &tr))
		doAfter := meetShellActionEnv(meetShellActionEnv(doTrue, doFalse), tr.breakEnv)
		after := meetShellActionEnv(envIn, meetShellActionEnv(doStart, doAfter))
		return after, after
	case *syntax.CaseClause:
		if out != nil && n.Word != nil {
			walkWordCmdSubsts(n.Word, envIn, depth, out)
		}
		after := envIn
		resumeIn := envIn
		fallthroughIn := envIn
		for _, item := range n.Items {
			itemIn := meetShellActionEnv(resumeIn, fallthroughIn)
			if out != nil {
				for _, pat := range item.Patterns {
					walkWordCmdSubsts(pat, itemIn, depth, out)
				}
			}
			brTrue, brFalse := walkStmtListWithLoops(item.Stmts, itemIn, depth, out, dryDepth, loops)
			brAfter := meetShellActionEnv(brTrue, brFalse)
			after = meetShellActionEnv(after, brAfter)
			switch item.Op {
			case syntax.Resume, syntax.ResumeKorn:
				// ;;& keeps testing later arms, so resumeIn stays sticky across subsequent ;; or ;;& arms.
				resumeIn = meetShellActionEnv(resumeIn, brAfter)
				fallthroughIn = envIn
			case syntax.Fallthrough:
				fallthroughIn = brAfter
			default:
				fallthroughIn = envIn
			}
		}
		return after, after
	case *syntax.TimeClause:
		return walkLarkCLIWritesWithLoops(n.Stmt, envIn, depth, out, dryDepth, loops)
	case *syntax.CoprocClause:
		_, _ = walkLarkCLIWritesWithLoops(n.Stmt, envIn, depth, out, dryDepth, nil)
		return envIn, envIn
	case *syntax.FuncDecl:
		// Walk function body with empty env: definition-time exports may be unset before call time.
		_, _ = walkLarkCLIWritesWithLoops(n.Body, shellActionEnv{}, depth, out, dryDepth, nil)
		return envIn, envIn
	case *syntax.CmdSubst:
		_, _ = walkStmtListWithLoops(n.Stmts, envIn, depth, out, dryDepth, nil)
		return envIn, envIn
	case *syntax.ProcSubst:
		_, _ = walkStmtListWithLoops(n.Stmts, envIn, depth, out, dryDepth, nil)
		return envIn, envIn
	case *syntax.TestClause:
		if out != nil {
			walkSubtreeSubsts(n.X, envIn, depth, out)
		}
		return envIn, envIn
	case *syntax.ArithmCmd:
		if out != nil {
			walkSubtreeSubsts(n.X, envIn, depth, out)
		}
		next := envIn
		if arithmMutatesActionID(n.X) {
			next.shell = ""
			if next.isExported {
				next.exported = ""
			}
		}
		return next, next
	case *syntax.DeclClause:
		if out != nil {
			for _, a := range n.Args {
				if a != nil {
					walkSubtreeSubsts(a, envIn, depth, out)
				}
			}
		}
		next := envIn
		if n.Variant != nil && n.Variant.Value == "export" {
			applyExportAssigns(n.Args, &next)
		} else if declAssignsTouchActionID(n.Args) {
			// Non-export declarations (declare/typeset/local/readonly/nameref) referencing
			// PERSONA_OUTBOUND_ACTION_ID fail closed (e.g. declare +x or declare VAR=bad).
			next.shell = ""
			next.exported = ""
			next.isExported = false
		}
		return next, next
	case *syntax.CallExpr:
		if len(n.Args) == 0 {
			// POSIX evaluates bare assignments left-to-right; each assignment updates next before
			// subsequent assignments expand command substitutions.
			next := envIn
			for _, a := range n.Assigns {
				if a == nil {
					continue
				}
				if out != nil {
					walkSubtreeSubsts(a, next, depth, out)
				}
				if val, set := extractActionIDFromAssign(a); set {
					next.shell = val
					if next.isExported {
						next.exported = val
					}
				}
			}
			return next, next
		}
		if out != nil {
			for _, a := range n.Assigns {
				if a != nil {
					walkSubtreeSubsts(a, envIn, depth, out)
				}
			}
		}
		assignActionID, assignSet := extractActionIDFromAssigns(n.Assigns)
		baseActionID := envIn.exported
		if assignSet {
			baseActionID = assignActionID
		}
		// POSIX expands command/process substitutions in arguments before exporting prefix
		// assignments to the invoked command, so $(...) sees envIn rather than assignActionID.
		if out != nil {
			for _, arg := range n.Args {
				walkWordCmdSubsts(arg, envIn, depth, out)
			}
		}
		words := make([]decodedWord, len(n.Args))
		for i, arg := range n.Args {
			val, dynamic, prefix := shellcmd.DecodeWord(arg, nil)
			words[i] = decodedWord{val: val, dynamic: dynamic, staticPrefix: prefix}
		}
		if builtinWords := unwrapShellBuiltinPrefix(words); len(builtinWords) > 0 && !builtinWords[0].dynamic {
			switch builtinWords[0].val {
			case "unset":
				next := envIn
				for _, w := range builtinWords[1:] {
					if (!w.dynamic && w.val == "PERSONA_OUTBOUND_ACTION_ID") ||
						(w.dynamic && strings.Contains(w.staticPrefix, "PERSONA_OUTBOUND_ACTION_ID")) {
						next.shell = ""
						next.exported = ""
						next.isExported = false
					}
				}
				return next, next
			case "export":
				next := envIn
				applyDecodedExportKill(builtinWords[1:], &next)
				return next, next
			case "declare", "typeset", "local", "readonly", "nameref":
				next := envIn
				if decodedArgsTouchActionID(builtinWords[1:]) {
					next.shell = ""
					next.exported = ""
					next.isExported = false
				}
				return next, next
			case "break":
				for _, lp := range loops {
					lp.breakEnv = meetShellActionEnv(lp.breakEnv, envIn)
				}
				return envIn, envIn
			case "continue":
				for _, lp := range loops {
					lp.contEnv = meetShellActionEnv(lp.contEnv, envIn)
				}
				return envIn, envIn
			}
		}
		if out == nil {
			return envIn, envIn
		}
		stripped, effActionID := stripCommandWrappersWithActionID(words, baseActionID)
		if len(stripped) == 0 {
			return envIn, envIn
		}
		if m, matched := matchLarkCLIWriteDecoded(stripped, effActionID); matched {
			*out = append(*out, m)
			return envIn, envIn
		}
		if depth < maxShellScriptRecursionDepth {
			if subScript, ok := extractSubshellScript(stripped); ok && strings.Contains(subScript, "lark-cli") {
				sub := findLarkCLIWritesDepth(subScript, effActionID, depth+1)
				for _, m := range sub {
					if len(*out) >= maxPostToolDocCommands*2 {
						break
					}
					*out = append(*out, m)
				}
			}
		}
		return envIn, envIn
	default:
		if out != nil {
			walkSubtreeSubsts(node, envIn, depth, out)
		}
		return envIn, envIn
	}
}

func unwrapShellBuiltinPrefix(words []decodedWord) []decodedWord {
	for len(words) > 0 {
		if words[0].dynamic {
			return nil
		}
		switch words[0].val {
		case "builtin":
			words = words[1:]
			if len(words) > 0 && !words[0].dynamic && words[0].val == "--" {
				words = words[1:]
			}
		case "command":
			words = words[1:]
			for len(words) > 0 && !words[0].dynamic {
				opt := words[0].val
				if opt == "--" {
					words = words[1:]
					break
				}
				if !strings.HasPrefix(opt, "-") || len(opt) == 1 {
					break
				}
				if strings.ContainsAny(opt[1:], "vV") {
					// command -v/-V inspects without executing.
					return nil
				}
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

func decodedArgsTouchActionID(words []decodedWord) bool {
	for _, w := range words {
		if w.dynamic {
			if strings.Contains(w.staticPrefix, "PERSONA_OUTBOUND_ACTION_ID") {
				return true
			}
			continue
		}
		name, _, _ := strings.Cut(w.val, "=")
		if name == "PERSONA_OUTBOUND_ACTION_ID" || strings.Contains(w.val, "PERSONA_OUTBOUND_ACTION_ID") {
			return true
		}
	}
	return false
}

func applyDecodedExportKill(words []decodedWord, env *shellActionEnv) {
	// Used only for wrapped `command export` / `builtin export`: fail closed on any unexport or
	// rewrite targeting PERSONA_OUTBOUND_ACTION_ID, and never grant new coverage through wrappers.
	unexport := false
	for _, w := range words {
		if w.dynamic {
			if strings.Contains(w.staticPrefix, "PERSONA_OUTBOUND_ACTION_ID") {
				env.shell = ""
				env.exported = ""
				env.isExported = false
			}
			continue
		}
		if w.val == "--" {
			continue
		}
		if strings.HasPrefix(w.val, "-") && !strings.HasPrefix(w.val, "--") && strings.ContainsRune(w.val[1:], 'n') {
			unexport = true
			continue
		}
		name, _, hasEq := strings.Cut(w.val, "=")
		if name == "PERSONA_OUTBOUND_ACTION_ID" || strings.Contains(w.val, "PERSONA_OUTBOUND_ACTION_ID") {
			env.exported = ""
			env.isExported = false
			if hasEq || !unexport {
				env.shell = ""
			}
		}
	}
}

func declAssignsTouchActionID(assigns []*syntax.Assign) bool {
	for _, a := range assigns {
		if a == nil {
			continue
		}
		if a.Name != nil && a.Name.Value == "PERSONA_OUTBOUND_ACTION_ID" {
			return true
		}
		if a.Name == nil && a.Value != nil {
			val, _, prefix := shellcmd.DecodeWord(a.Value, nil)
			if strings.Contains(val, "PERSONA_OUTBOUND_ACTION_ID") || strings.Contains(prefix, "PERSONA_OUTBOUND_ACTION_ID") {
				return true
			}
		}
	}
	return false
}

func arithmMutatesActionID(expr syntax.ArithmExpr) bool {
	if expr == nil {
		return false
	}
	mutated := false
	syntax.Walk(expr, func(node syntax.Node) bool {
		if mutated {
			return false
		}
		switch n := node.(type) {
		case *syntax.BinaryArithm:
			switch n.Op {
			case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn,
				syntax.RemAssgn, syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn:
				if arithmNodeContainsActionID(n.X) {
					mutated = true
					return false
				}
			}
		case *syntax.UnaryArithm:
			if n.Op == syntax.Inc || n.Op == syntax.Dec {
				if arithmNodeContainsActionID(n.X) {
					mutated = true
					return false
				}
			}
		}
		return true
	})
	return mutated
}

func arithmNodeContainsActionID(node syntax.Node) bool {
	if node == nil {
		return false
	}
	found := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if found {
			return false
		}
		if lit, ok := n.(*syntax.Lit); ok && lit.Value == "PERSONA_OUTBOUND_ACTION_ID" {
			found = true
			return false
		}
		return true
	})
	return found
}

func walkWordCmdSubsts(w *syntax.Word, env shellActionEnv, depth int, out *[]matchedCLIWrite) {
	if w == nil || out == nil {
		return
	}
	walkSubtreeSubsts(w, env, depth, out)
}

func walkSubtreeSubsts(root syntax.Node, env shellActionEnv, depth int, out *[]matchedCLIWrite) {
	if root == nil || out == nil || len(*out) >= maxPostToolDocCommands*2 {
		return
	}
	syntax.Walk(root, func(node syntax.Node) bool {
		if len(*out) >= maxPostToolDocCommands*2 {
			return false
		}
		if node == root {
			return true
		}
		switch n := node.(type) {
		case *syntax.CmdSubst:
			_, _ = walkLarkCLIWrites(n, env, depth, out)
			return false
		case *syntax.ProcSubst:
			_, _ = walkLarkCLIWrites(n, env, depth, out)
			return false
		case *syntax.Stmt:
			_, _ = walkLarkCLIWrites(n, env, depth, out)
			return false
		case *syntax.CallExpr:
			_, _ = walkLarkCLIWrites(n, env, depth, out)
			return false
		}
		return true
	})
}

func applyExportAssigns(assigns []*syntax.Assign, env *shellActionEnv) {
	unexport := false
	invalidOpt := false
	endOfOpts := false
	for _, a := range assigns {
		if a == nil {
			continue
		}
		if a.Name == nil {
			if a.Value == nil {
				continue
			}
			val, dynamic, prefix := shellcmd.DecodeWord(a.Value, nil)
			if !endOfOpts {
				if dynamic {
					invalidOpt = true
					continue
				}
				if val == "--" {
					endOfOpts = true
					continue
				}
				if (strings.HasPrefix(val, "-") || strings.HasPrefix(val, "+")) && len(val) > 1 {
					if strings.HasPrefix(val, "-") && !strings.HasPrefix(val, "--") {
						for _, ch := range val[1:] {
							switch ch {
							case 'n':
								unexport = true
							case 'p':
							default:
								invalidOpt = true
							}
						}
					} else {
						invalidOpt = true
					}
					continue
				}
			}
			endOfOpts = true
			if strings.Contains(val, "PERSONA_OUTBOUND_ACTION_ID") || strings.Contains(prefix, "PERSONA_OUTBOUND_ACTION_ID") {
				env.exported = ""
				env.isExported = false
				if strings.Contains(val, "=") || strings.Contains(prefix, "=") {
					env.shell = ""
				}
			}
			continue
		}
		endOfOpts = true
		if a.Name.Value != "PERSONA_OUTBOUND_ACTION_ID" {
			continue
		}
		if unexport {
			env.exported = ""
			env.isExported = false
			continue
		}
		if invalidOpt {
			// Unsupported or dynamic export flags (e.g. -f, -z) never grant new coverage.
			continue
		}
		if a.Index != nil {
			// Array subscript assignment (e.g. export PERSONA_OUTBOUND_ACTION_ID[0]=<id>)
			// cannot export a valid scalar string; fail closed.
			env.shell = ""
			env.exported = ""
			continue
		}
		if a.Naked {
			env.isExported = true
			env.exported = env.shell
			continue
		}
		var parsed proto.OutboundActionID
		if !a.Append && a.Array == nil && a.Value != nil {
			val, dynamic, _ := shellcmd.DecodeWord(a.Value, nil)
			if !dynamic {
				parsed = normalizeValidOutboundActionID(val)
			}
		}
		env.shell = parsed
		env.exported = parsed
		env.isExported = true
	}
}

func isPOSIXShellBinary(word string) bool {
	if word == "" || strings.HasPrefix(word, "-") {
		return false
	}
	base := path.Base(strings.ReplaceAll(strings.TrimPrefix(word, "="), "\\", "/"))
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh":
		return true
	}
	return false
}

func extractSubshellScript(words []decodedWord) (string, bool) {
	if len(words) < 3 || words[0].dynamic || !isPOSIXShellBinary(words[0].val) {
		return "", false
	}
	hasC := false
	endOfFlags := false
	for i := 1; i < len(words); i++ {
		dw := words[i]
		if !endOfFlags {
			if dw.dynamic {
				return "", false
			}
			w := dw.val
			if w == "--" {
				endOfFlags = true
				continue
			}
			if w == "-o" || w == "+o" {
				if i+1 < len(words) {
					i++
				}
				continue
			}
			if strings.HasPrefix(w, "-") && len(w) > 1 {
				if !strings.HasPrefix(w, "--") && strings.ContainsRune(w[1:], 'c') {
					hasC = true
				}
				continue
			}
			if strings.HasPrefix(w, "+") && len(w) > 1 {
				continue
			}
		}
		if !hasC || dw.dynamic || strings.TrimSpace(dw.val) == "" {
			return "", false
		}
		return dw.val, true
	}
	return "", false
}

func extractActionIDFromAssign(a *syntax.Assign) (proto.OutboundActionID, bool) {
	if a == nil || a.Name == nil || a.Name.Value != "PERSONA_OUTBOUND_ACTION_ID" {
		return "", false
	}
	if a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
		return "", true
	}
	val, dynamic, _ := shellcmd.DecodeWord(a.Value, nil)
	if dynamic {
		return "", true
	}
	return normalizeValidOutboundActionID(val), true
}

func extractActionIDFromAssigns(assigns []*syntax.Assign) (proto.OutboundActionID, bool) {
	var actionID proto.OutboundActionID
	var set bool
	for _, a := range assigns {
		if val, ok := extractActionIDFromAssign(a); ok {
			actionID = val
			set = true
		}
	}
	return actionID, set
}

func normalizeValidOutboundActionID(raw string) proto.OutboundActionID {
	s := strings.TrimSpace(raw)
	if len(s) != 36 || !strings.HasPrefix(s, "obe_") {
		return ""
	}
	for i := 4; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return ""
		}
	}
	return proto.OutboundActionID(strings.ToLower(s))
}

func stripCommandWrappersWithActionID(words []decodedWord, inherited proto.OutboundActionID) ([]decodedWord, proto.OutboundActionID) {
	actionID := inherited
	for len(words) > 0 {
		w := words[0]
		if w.dynamic {
			if shellcmd.IsAssignment(w.staticPrefix) {
				if name, _, _ := strings.Cut(w.staticPrefix, "="); name == "PERSONA_OUTBOUND_ACTION_ID" {
					actionID = ""
				}
				words = words[1:]
				continue
			}
			return nil, actionID
		}
		if w.val == "" {
			return nil, actionID
		}
		if shellcmd.IsAssignment(w.val) {
			name, val, _ := strings.Cut(w.val, "=")
			if name == "PERSONA_OUTBOUND_ACTION_ID" {
				actionID = normalizeValidOutboundActionID(val)
			}
			words = words[1:]
			continue
		}
		if strings.HasPrefix(w.val, "-") {
			return words, actionID
		}
		base := path.Base(strings.ReplaceAll(strings.TrimPrefix(w.val, "="), "\\", "/"))
		if !shellcmd.WrapperPrograms[base] {
			return words, actionID
		}
		words = words[1:]
		valOpts := shellcmd.WrapperValueOptions[base]
		for len(words) > 0 {
			opt := words[0]
			if opt.dynamic {
				if base == "env" && shellcmd.IsAssignment(opt.staticPrefix) {
					if name, _, _ := strings.Cut(opt.staticPrefix, "="); name == "PERSONA_OUTBOUND_ACTION_ID" {
						actionID = ""
					}
					words = words[1:]
					continue
				}
				break
			}
			if opt.val == "--" {
				words = words[1:]
				break
			}
			if base == "env" && opt.val == "-" {
				actionID = ""
				words = words[1:]
				continue
			}
			if base == "env" && shellcmd.IsAssignment(opt.val) {
				name, val, _ := strings.Cut(opt.val, "=")
				if name == "PERSONA_OUTBOUND_ACTION_ID" {
					actionID = normalizeValidOutboundActionID(val)
				}
				words = words[1:]
				continue
			}
			if !strings.HasPrefix(opt.val, "-") || len(opt.val) == 1 {
				break
			}
			if name, val, hasEq := strings.Cut(opt.val, "="); hasEq {
				if base == "env" && (name == "-u" || name == "--unset") && val == "PERSONA_OUTBOUND_ACTION_ID" {
					actionID = ""
				}
				words = words[1:]
				continue
			}
			if base == "env" && (opt.val == "--ignore-environment" || (!strings.HasPrefix(opt.val, "--") && strings.ContainsRune(opt.val[1:], 'i'))) {
				actionID = ""
			}
			if base == "env" && !strings.HasPrefix(opt.val, "--") {
				if idx := strings.IndexByte(opt.val[1:], 'u'); idx >= 0 {
					attached := opt.val[1+idx+1:]
					if attached == "PERSONA_OUTBOUND_ACTION_ID" {
						actionID = ""
						words = words[1:]
						continue
					}
					if attached != "" {
						words = words[1:]
						continue
					}
					if len(words) < 2 {
						return nil, actionID
					}
					if words[1].dynamic || words[1].val == "PERSONA_OUTBOUND_ACTION_ID" {
						actionID = ""
					}
					words = words[2:]
					continue
				}
			}
			if base == "exec" && !strings.HasPrefix(opt.val, "--") {
				if strings.ContainsRune(opt.val[1:], 'c') {
					actionID = ""
				}
				if strings.HasSuffix(opt.val, "a") {
					if len(words) < 2 {
						return nil, actionID
					}
					words = words[2:]
					continue
				}
			}
			if valOpts[opt.val] {
				if len(words) < 2 {
					return nil, actionID
				}
				if base == "env" && (opt.val == "-u" || opt.val == "--unset") && (words[1].dynamic || words[1].val == "PERSONA_OUTBOUND_ACTION_ID") {
					actionID = ""
				}
				words = words[2:]
				continue
			}
			words = words[1:]
		}
		if base == "timeout" {
			// Consume mandatory timeout duration operand (static or dynamic).
			if len(words) < 2 {
				return nil, actionID
			}
			words = words[1:]
		}
	}
	return words, actionID
}

func isLarkCLIBodyFlag(name string) bool {
	switch name {
	case "--body", "-d", "--data", "--data-raw", "--data-binary", "--body-file", "--json":
		return true
	}
	return false
}

func matchLarkCLIWriteDecoded(words []decodedWord, actionID proto.OutboundActionID) (matchedCLIWrite, bool) {
	if len(words) < 3 || words[0].dynamic || !isLarkCLIBinary(words[0].val) {
		return matchedCLIWrite{}, false
	}
	var positional []decodedWord
	var flagDoc, urlFlag, methodFlag string
	var dryRun, helpFlag, hasBodyFlag, endOfFlags bool
	for i := 1; i < len(words); i++ {
		dw := words[i]
		w := dw.val
		if !endOfFlags {
			if dw.dynamic {
				if strings.HasPrefix(dw.staticPrefix, "-d") && len(dw.val) > 2 {
					hasBodyFlag = true
					continue
				}
				if name, _, hasEq := strings.Cut(dw.staticPrefix, "="); hasEq && strings.HasPrefix(name, "-") {
					if isLarkCLIBodyFlag(name) {
						hasBodyFlag = true
					}
					continue
				}
				if strings.HasPrefix(dw.staticPrefix, "-") {
					continue
				}
				if w != "" {
					positional = append(positional, dw)
				}
				continue
			}
			if w == "" {
				continue
			}
			if w == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(w, "-") {
				if w == "-h" || w == "--help" {
					helpFlag = true
					continue
				}
				if name, val, hasEq := strings.Cut(w, "="); hasEq {
					switch {
					case isDocRefFlag(name):
						if !strings.HasPrefix(val, "@") {
							flagDoc = val
						}
					case name == "--url":
						if !strings.HasPrefix(val, "@") {
							urlFlag = val
						}
					case name == "--method" || name == "-X":
						methodFlag = strings.ToUpper(strings.TrimSpace(val))
					case isLarkCLIBodyFlag(name):
						hasBodyFlag = true
					case name == "--dry-run":
						dryRun = !strings.EqualFold(strings.TrimSpace(val), "false") && strings.TrimSpace(val) != "0"
					}
					continue
				}
				if w == "--dry-run" {
					dryRun = true
					continue
				}
				if w == "--method" || w == "-X" {
					if i+1 < len(words) {
						i++
						if !words[i].dynamic {
							methodFlag = strings.ToUpper(strings.TrimSpace(words[i].val))
						}
					}
					continue
				}
				if strings.HasPrefix(w, "-X") && len(w) > 2 {
					methodFlag = strings.ToUpper(strings.TrimSpace(w[2:]))
					continue
				}
				if strings.HasPrefix(w, "-d") && len(w) > 2 {
					hasBodyFlag = true
					continue
				}
				if isLarkCLIBodyFlag(w) {
					hasBodyFlag = true
					if i+1 < len(words) {
						i++
					}
					continue
				}
				if isDocRefFlag(w) {
					if i+1 < len(words) {
						i++
						if !words[i].dynamic && !strings.HasPrefix(words[i].val, "@") {
							flagDoc = words[i].val
						}
					}
					continue
				}
				if w == "--url" {
					if i+1 < len(words) {
						i++
						if !words[i].dynamic && !strings.HasPrefix(words[i].val, "@") {
							urlFlag = words[i].val
						}
					}
					continue
				}
				if larkCLIFlagTakesValue(w) && i+1 < len(words) {
					i++
				}
				continue
			}
		}
		if w != "" {
			positional = append(positional, dw)
		}
	}
	if dryRun || helpFlag || len(positional) < 2 || positional[0].dynamic {
		return matchedCLIWrite{}, false
	}
	switch positional[0].val {
	case "docs":
		if positional[1].dynamic {
			return matchedCLIWrite{}, false
		}
		switch positional[1].val {
		case "+create":
			return matchedCLIWrite{
				method:   http.MethodPost,
				path:     "/docs/+create",
				flagDoc:  flagDoc,
				isDoc:    true,
				actionID: actionID,
			}, true
		case "+update":
			if flagDoc == "" && urlFlag != "" {
				flagDoc = urlFlag
			}
			return matchedCLIWrite{
				method:   http.MethodPost,
				path:     "/docs/+update",
				flagDoc:  flagDoc,
				isDoc:    true,
				actionID: actionID,
			}, true
		case "+block-replace", "+block_replace":
			if flagDoc == "" && urlFlag != "" {
				flagDoc = urlFlag
			}
			return matchedCLIWrite{
				method:   http.MethodPost,
				path:     "/docs/+block-replace",
				flagDoc:  flagDoc,
				isDoc:    true,
				actionID: actionID,
			}, true
		}
	case "im":
		if positional[1].dynamic {
			return matchedCLIWrite{}, false
		}
		switch positional[1].val {
		case "+messages-send":
			return matchedCLIWrite{
				method:   http.MethodPost,
				path:     "/im/+messages-send",
				isDoc:    false,
				actionID: actionID,
			}, true
		case "+messages-reply":
			return matchedCLIWrite{
				method:   http.MethodPost,
				path:     "/im/+messages-reply",
				isDoc:    false,
				actionID: actionID,
			}, true
		case "+messages-edit":
			return matchedCLIWrite{
				method:   http.MethodPatch,
				path:     "/im/+messages-edit",
				isDoc:    false,
				actionID: actionID,
			}, true
		case "messages":
			if len(positional) >= 3 && !positional[2].dynamic {
				switch positional[2].val {
				case "create":
					return matchedCLIWrite{
						method:   http.MethodPost,
						path:     "/im/messages/create",
						isDoc:    false,
						actionID: actionID,
					}, true
				case "patch":
					return matchedCLIWrite{
						method:   http.MethodPatch,
						path:     "/im/messages/patch",
						isDoc:    false,
						actionID: actionID,
					}, true
				case "forward":
					return matchedCLIWrite{
						method:   http.MethodPost,
						path:     "/im/messages/forward",
						isDoc:    false,
						actionID: actionID,
					}, true
				}
			}
		}
	case "api":
		return matchLarkCLIAPIWrite(positional[1:], methodFlag, hasBodyFlag, flagDoc, actionID)
	}
	return matchedCLIWrite{}, false
}

func matchLarkCLIAPIWrite(args []decodedWord, methodFlag string, hasBodyFlag bool, flagDoc string, actionID proto.OutboundActionID) (matchedCLIWrite, bool) {
	if len(args) == 0 {
		return matchedCLIWrite{}, false
	}
	method := methodFlag
	var pathWord decodedWord
	if !args[0].dynamic && isHTTPMethodToken(args[0].val) {
		if method == "" {
			method = strings.ToUpper(args[0].val)
		}
		if len(args) < 2 {
			return matchedCLIWrite{}, false
		}
		pathWord = args[1]
	} else {
		pathWord = args[0]
		if method == "" && hasBodyFlag {
			method = http.MethodPost
		}
	}
	if method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch {
		return matchedCLIWrite{}, false
	}
	cleanPath := extractLarkAPIPath(pathWord.val, pathWord.dynamic)
	segs, ok := parseSafeRouteSegments(cleanPath)
	if !ok || len(segs) < 3 || !strings.EqualFold(segs[0], "open-apis") || !isSafeAPIVersionSegment(segs[2]) {
		return matchedCLIWrite{}, false
	}
	switch strings.ToLower(segs[1]) {
	case "docx", "doc":
		if isDocumentConvertUtilityRoute(cleanPath) {
			return matchedCLIWrite{}, false
		}
		for _, seg := range segs[3:] {
			switch strings.ToLower(seg) {
			case "comments", "comment", "share", "search", "export", "permission", "permissions", "download", "convert":
				return matchedCLIWrite{}, false
			}
		}
		docRef := flagDoc
		if docRef == "" {
			docRef = extractDocRefFromRoutePath(cleanPath)
		}
		if isOpaqueLarkEntitySegment(docRef) {
			docRef = ""
		}
		sanitized := sanitizeDocAPIWritePath(segs)
		if sanitized == "" {
			return matchedCLIWrite{}, false
		}
		return matchedCLIWrite{
			method:   method,
			path:     sanitized,
			flagDoc:  docRef,
			isDoc:    true,
			actionID: actionID,
		}, true
	case "im":
		if len(segs) < 4 || !strings.EqualFold(segs[3], "messages") {
			return matchedCLIWrite{}, false
		}
		for _, seg := range segs[4:] {
			if strings.EqualFold(seg, "reactions") || strings.EqualFold(seg, "read_users") {
				return matchedCLIWrite{}, false
			}
		}
		ver := strings.ToLower(segs[2])
		if len(segs) == 4 {
			return matchedCLIWrite{
				method:   method,
				path:     "/open-apis/im/" + ver + "/messages",
				isDoc:    false,
				actionID: actionID,
			}, true
		}
		if len(segs) == 5 && (method == http.MethodPut || method == http.MethodPatch) {
			return matchedCLIWrite{
				method:   method,
				path:     "/open-apis/im/" + ver + "/messages/_",
				isDoc:    false,
				actionID: actionID,
			}, true
		}
		if len(segs) == 6 && (strings.EqualFold(segs[5], "reply") || strings.EqualFold(segs[5], "replies")) {
			return matchedCLIWrite{
				method:   method,
				path:     "/open-apis/im/" + ver + "/messages/_/" + strings.ToLower(segs[5]),
				isDoc:    false,
				actionID: actionID,
			}, true
		}
	}
	return matchedCLIWrite{}, false
}

func isHTTPMethodToken(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return true
	}
	return false
}

func extractLarkAPIPath(raw string, dynamic bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	beforeQuery, _, _ := strings.Cut(s, "?")
	low := strings.ToLower(beforeQuery)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		if u, err := url.Parse(beforeQuery); err == nil && u.Path != "" {
			beforeQuery = u.EscapedPath()
		} else if idx := strings.Index(low, "/open-apis/"); idx >= 0 {
			beforeQuery = beforeQuery[idx:]
		} else {
			return ""
		}
	}
	if !strings.HasPrefix(beforeQuery, "/") && strings.HasPrefix(strings.ToLower(beforeQuery), "open-apis/") {
		beforeQuery = "/" + beforeQuery
	}
	if dynamic || strings.Contains(beforeQuery, "$") {
		parts := strings.Split(beforeQuery, "/")
		for i, seg := range parts {
			if strings.Contains(seg, "$") {
				parts[i] = "_"
			}
		}
		beforeQuery = strings.Join(parts, "/")
	}
	return beforeQuery
}

func isSafeAPIVersionSegment(seg string) bool {
	if len(seg) < 2 || len(seg) > 8 || (seg[0] != 'v' && seg[0] != 'V') {
		return false
	}
	for i := 1; i < len(seg); i++ {
		if seg[i] < '0' || seg[i] > '9' {
			return false
		}
	}
	return true
}

func isOpaqueLarkEntitySegment(seg string) bool {
	low := strings.ToLower(seg)
	return strings.HasPrefix(low, "om_") || strings.HasPrefix(low, "oc_") || strings.HasPrefix(low, "ou_")
}

func isSafeDocAPIStructuralSegment(seg string) bool {
	if isReservedDocSegment(seg) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(seg)) {
	case "children", "descendant", "batch_delete", "tables":
		return true
	}
	return false
}

func sanitizeDocAPIWritePath(segs []string) string {
	if len(segs) < 3 {
		return ""
	}
	cleaned := make([]string, 0, len(segs))
	cleaned = append(cleaned, "open-apis", strings.ToLower(segs[1]), strings.ToLower(segs[2]))
	for _, seg := range segs[3:] {
		if isSafeDocAPIStructuralSegment(seg) {
			cleaned = append(cleaned, strings.ToLower(seg))
			continue
		}
		cleaned = append(cleaned, "_")
	}
	out := "/" + strings.Join(cleaned, "/")
	if len(out) > maxGateDocRefBytes {
		return ""
	}
	return out
}

type matchedCLIDocWrite struct {
	subcmd  string
	flagDoc string
}

func observePostToolDocWrites(toolName string, toolInput, toolResponse []byte) (obs []DocWriteObservation, missingRef bool) {
	if !isShellExecTool(toolName) || !bytes.Contains(toolInput, []byte("lark-cli")) {
		return nil, false
	}
	var in postToolBashInput
	if !decodeJSONObjectRelaxed(toolInput, &in) {
		return nil, false
	}
	cmd := strings.TrimSpace(in.Command.val)
	if cmd == "" {
		cmd = strings.TrimSpace(in.Cmd.val)
	}
	if cmd == "" || !strings.Contains(cmd, "lark-cli") {
		return nil, false
	}
	matches := findLarkCLIDocWrites(cmd)
	if len(matches) == 0 {
		return nil, false
	}
	respRef, failed := inspectPostToolResponse(toolResponse)
	if failed {
		return nil, false
	}
	seen := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		ref := sanitizeDocRefTokenOrURL(m.flagDoc)
		// Only borrow a single response ref when unambiguous (one matched command).
		if ref == "" && len(matches) == 1 {
			ref = respRef
		}
		if ref == "" {
			missingRef = true
			continue
		}
		key := m.subcmd + "\x00" + ref
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		obs = append(obs, DocWriteObservation{
			command: "lark-cli",
			method:  http.MethodPost,
			path:    "/docs/" + m.subcmd,
			docRef:  ref,
		})
		if len(obs) >= maxPostToolDocCommands {
			break
		}
	}
	return obs, missingRef
}

func isShellExecTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "shell", "shell_command", "exec_command":
		return true
	}
	return false
}

func findLarkCLIDocWrites(cmd string) []matchedCLIDocWrite {
	var out []matchedCLIDocWrite
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err == nil && tree != nil {
		syntax.Walk(tree, func(node syntax.Node) bool {
			if len(out) >= maxPostToolDocCommands*2 {
				return false
			}
			call, isCall := node.(*syntax.CallExpr)
			if !isCall || len(call.Args) == 0 {
				return true
			}
			words := make([]string, len(call.Args))
			for i, arg := range call.Args {
				val, dynamic, _ := shellcmd.DecodeWord(arg, nil)
				if !dynamic {
					words[i] = val
				}
			}
			if sc, doc, matched := matchLarkCLIDocWriteArgs(words); matched {
				out = append(out, matchedCLIDocWrite{subcmd: sc, flagDoc: doc})
			}
			return true
		})
		return out
	}
	for _, chunk := range splitBasicShellCommands(cmd) {
		if len(out) >= maxPostToolDocCommands*2 {
			break
		}
		if sc, doc, matched := matchLarkCLIDocWriteArgs(chunk); matched {
			out = append(out, matchedCLIDocWrite{subcmd: sc, flagDoc: doc})
		}
	}
	return out
}

func isDocRefFlag(name string) bool {
	switch name {
	case "--doc", "--doc-id", "--doc-url", "--doc-token", "--document":
		return true
	}
	return false
}

func matchLarkCLIDocWriteArgs(words []string) (subcmd, flagDoc string, ok bool) {
	words = stripCommandWrappers(words)
	if len(words) < 3 || !isLarkCLIBinary(words[0]) {
		return "", "", false
	}
	var positional []string
	var urlFlag string
	var dryRun, helpFlag, endOfFlags bool
	for i := 1; i < len(words); i++ {
		w := words[i]
		if w == "" {
			continue
		}
		if !endOfFlags {
			if w == "--" {
				endOfFlags = true
				continue
			}
			if strings.HasPrefix(w, "-") {
				if w == "-h" || w == "--help" {
					helpFlag = true
					continue
				}
				if name, val, hasEq := strings.Cut(w, "="); hasEq {
					switch {
					case isDocRefFlag(name):
						if !strings.HasPrefix(val, "@") {
							flagDoc = val
						}
					case name == "--url":
						if !strings.HasPrefix(val, "@") {
							urlFlag = val
						}
					case name == "--dry-run":
						dryRun = !strings.EqualFold(strings.TrimSpace(val), "false") && strings.TrimSpace(val) != "0"
					}
					continue
				}
				if w == "--dry-run" {
					dryRun = true
					continue
				}
				if isDocRefFlag(w) {
					if i+1 < len(words) {
						i++
						if !strings.HasPrefix(words[i], "@") {
							flagDoc = words[i]
						}
					}
					continue
				}
				if w == "--url" {
					if i+1 < len(words) {
						i++
						if !strings.HasPrefix(words[i], "@") {
							urlFlag = words[i]
						}
					}
					continue
				}
				if larkCLIFlagTakesValue(w) && i+1 < len(words) {
					i++
				}
				continue
			}
		}
		positional = append(positional, w)
	}
	if dryRun || helpFlag || len(positional) < 2 {
		return "", "", false
	}
	if positional[0] == "docs" && (positional[1] == "+create" || positional[1] == "+update") {
		if positional[1] == "+update" && flagDoc == "" && urlFlag != "" {
			flagDoc = urlFlag
		}
		return positional[1], flagDoc, true
	}
	return "", "", false
}

func stripCommandWrappers(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		if w == "" {
			return nil
		}
		if strings.Contains(w, "=") && !strings.HasPrefix(w, "=") && !strings.HasPrefix(w, "-") {
			words = words[1:]
			continue
		}
		switch w {
		case "env", "command", "nohup":
			words = words[1:]
		case "timeout":
			if len(words) < 3 {
				return nil
			}
			words = words[2:]
		default:
			return words
		}
	}
	return words
}

func isLarkCLIBinary(word string) bool {
	if word == "" || strings.HasPrefix(word, "-") {
		return false
	}
	clean := strings.TrimPrefix(word, "=")
	return path.Base(strings.ReplaceAll(clean, "\\", "/")) == "lark-cli"
}

func larkCLIFlagTakesValue(flag string) bool {
	switch flag {
	case "--title", "--markdown", "--content", "--text", "--xml", "--mode",
		"--data", "--data-raw", "--data-binary", "--body-file", "--json", "--params", "--values", "--fields",
		"--method", "-X", "--body", "-d", "--header", "-H", "--timeout", "--query", "-q",
		"--receive-id", "--receive-id-type", "--chat-id", "--message-id", "--msg-type",
		"--uuid", "--user-id", "--open-id", "--id-type",
		"--profile", "--config", "--format", "--as", "--output",
		"--folder", "--folder-token", "--wiki-node", "--parent",
		"--doc", "--doc-id", "--doc-url", "--document", "--doc-token", "--url", "--account", "--tenant",
		"--env", "--host", "--file", "--block", "--block-id",
		"-p", "-c", "-f", "-o":
		return true
	}
	return false
}

func splitBasicShellCommands(cmd string) [][]string {
	var commands [][]string
	var words []string
	var cur strings.Builder
	var quote byte
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	flushCmd := func() {
		flushWord()
		if len(words) > 0 {
			commands = append(commands, words)
			words = nil
		}
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if quote == '"' && c == '\\' && i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case ';', '\n':
			flushCmd()
		case '&', '|':
			if i+1 < len(cmd) && cmd[i+1] == c {
				i++
			}
			flushCmd()
		case ' ', '\t', '\r':
			flushWord()
		case '\'', '"':
			quote = c
			inWord = true
		case '\\':
			inWord = true
			if i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			}
		default:
			inWord = true
			cur.WriteByte(c)
		}
	}
	flushCmd()
	return commands
}

func inspectPostToolResponse(raw []byte) (docRef string, failed bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return "", false
		}
		return inspectPostToolText(text)
	}
	if trimmed[0] == '{' {
		var env postToolBashResponse
		if !decodeJSONObjectRelaxed(trimmed, &env) {
			return "", false
		}
		if (env.ExitCode.set && env.ExitCode.val != 0) ||
			(env.ExitCodeCamel.set && env.ExitCodeCamel.val != 0) ||
			(env.ReturnCode.set && env.ReturnCode.val != 0) ||
			(env.ReturnCodeSnake.set && env.ReturnCodeSnake.val != 0) ||
			(env.Code.set && env.Code.val != 0) ||
			(env.Interrupted.set && env.Interrupted.val) ||
			(env.Failed.set && env.Failed.val) ||
			(env.FailedCamel.set && env.FailedCamel.val) ||
			(env.Ok.set && !env.Ok.val) ||
			(env.Success.set && !env.Success.val) ||
			env.ErrFlag.flagged {
			return "", true
		}
		var foundRef string
		for _, text := range []jsonString{env.Stdout, env.Output, env.Content} {
			if strings.TrimSpace(text.val) == "" {
				continue
			}
			ref, innerFailed := inspectPostToolText(text.val)
			if innerFailed {
				return "", true
			}
			if foundRef == "" && ref != "" {
				foundRef = ref
			}
		}
		if foundRef != "" {
			return foundRef, false
		}
		return extractDocRefFromRespJSON(trimmed)
	}
	return inspectPostToolText(string(trimmed))
}

func inspectPostToolText(text string) (docRef string, failed bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", false
	}
	if strings.HasPrefix(trimmed, "Error:") || hasNonZeroExitLine(trimmed) {
		return "", true
	}
	var firstRef string
	for pos, objects := 0, 0; pos < len(trimmed) && objects < maxPostToolJSONObjects; {
		rel := strings.IndexByte(trimmed[pos:], '{')
		if rel < 0 {
			break
		}
		start := pos + rel
		dec := json.NewDecoder(strings.NewReader(trimmed[start:]))
		var env gateDocRespEnvelope
		err := dec.Decode(&env)
		var typeErr *json.UnmarshalTypeError
		if err != nil && !errors.As(err, &typeErr) {
			pos = start + 1
			continue
		}
		objects++
		if env.hasFailure() {
			return "", true
		}
		if firstRef == "" {
			firstRef = env.docRef()
		}
		adv := int(dec.InputOffset())
		if adv <= 0 {
			adv = 1
		}
		pos = start + adv
	}
	if firstRef != "" {
		return firstRef, false
	}
	if ref := scanTextForDocURL(trimmed); ref != "" {
		return ref, false
	}
	return scanTextForDocPath(trimmed), false
}

func hasNonZeroExitLine(text string) bool {
	for _, prefix := range []string{"Exit code ", "exit code ", "exit status "} {
		idx := 0
		for idx < len(text) {
			pos := strings.Index(text[idx:], prefix)
			if pos < 0 {
				break
			}
			start := idx + pos + len(prefix)
			if start < len(text) && text[start] >= '1' && text[start] <= '9' {
				return true
			}
			idx = start
		}
	}
	return false
}

func scanTextForDocURL(text string) string {
	n := len(text)
	for i := 0; i < n; {
		if (i == 0 || !isASCIIAlpha(text[i-1])) &&
			((n-i >= 8 && strings.EqualFold(text[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(text[i:i+7], "http://"))) {
			start := i
			for i < n {
				r, sz := utf8.DecodeRuneInString(text[i:])
				if isScanTerminator(r) {
					break
				}
				i += sz
			}
			cand := strings.TrimRight(text[start:i], ".,;:!?)")
			if clean := sanitizeDocURL(cand); clean != "" && urlHasDocSegment(clean) {
				return clean
			}
			continue
		}
		i++
	}
	return ""
}

func urlHasDocSegment(cleanURL string) bool {
	u, err := url.Parse(cleanURL)
	if err != nil {
		return false
	}
	segs, ok := parseSafeRouteSegments(u.EscapedPath())
	if !ok {
		return false
	}
	for i := 0; i+1 < len(segs); i++ {
		switch strings.ToLower(segs[i]) {
		case "docx", "wiki", "docs":
			if cleanDocPathToken(segs[i+1]) != "" {
				return true
			}
		}
	}
	return false
}

func scanTextForDocPath(text string) string {
	for _, kind := range []string{"docx", "wiki", "docs"} {
		marker := "/" + kind + "/"
		idx := 0
		for idx < len(text) {
			pos := strings.Index(text[idx:], marker)
			if pos < 0 {
				break
			}
			start := idx + pos + len(marker)
			if matchPos := idx + pos; matchPos > 0 && !isPathPrefixBoundary(text[matchPos-1]) {
				idx = start
				continue
			}
			end := start
			for end < len(text) && end-start < maxDocTokenBytes+1 {
				c := text[end]
				if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
					break
				}
				end++
			}
			if tok := cleanDocPathToken(text[start:end]); tok != "" {
				return "feishu:" + kind + "/" + tok
			}
			idx = start
		}
	}
	return ""
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isPathPrefixBoundary(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '"', '\'', ':', '(', '[', '{', '=', ',':
		return true
	}
	return false
}

func isScanTerminator(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '<', '>', '"', '\'', ')', ']', '}', '`', '\\',
		'。', '，', '；', '：', '）', '】', '》', '、':
		return true
	}
	return unicode.IsControl(r)
}
