package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const reportToSupervisorTool = "report_to_supervisor"

type jsonField struct {
	key string
	val json.RawMessage
}

// reportArtifactArgs inspects relative file/image paths in report_to_supervisor criteria[].artifacts[]
// against the local agent working directory. JSON keys are matched case-insensitively (matching Go's
// encoding/json EqualFold decoding on the hub) and duplicate/conflicting keys fail closed. Clean
// in-workspace files that exist locally are resolved to canonical absolute paths after verifying no
// component traverses ".." or escapes the workspace root through a symlink. Unsafe relative paths,
// root/unverifiable local workspaces, and symlink escapes are rejected immediately without leaking
// path content.
func reportArtifactArgs(args json.RawMessage, cwd string) (json.RawMessage, error) {
	top, ok, err := decodeJSONObjectFields(args)
	if err != nil || !ok {
		return args, nil
	}
	criteriaIdx, rawCriteria, conflict, hasCriteria := findFoldField(top, "criteria")
	if conflict {
		return nil, fmt.Errorf(`report_to_supervisor: conflicting duplicate keys for "criteria"; provide each key once in lowercase`)
	}
	if !hasCriteria {
		return args, nil
	}
	var criteriaRaw []json.RawMessage
	if err := json.Unmarshal(rawCriteria, &criteriaRaw); err != nil || len(criteriaRaw) == 0 {
		return args, nil
	}
	changed := false
	for ci, critBytes := range criteriaRaw {
		crit, isObj, decErr := decodeJSONObjectFields(critBytes)
		if decErr != nil || !isObj {
			continue
		}
		artsIdx, rawArtifacts, artsConflict, hasArts := findFoldField(crit, "artifacts")
		if artsConflict {
			return nil, fmt.Errorf(`criteria[%d]: conflicting duplicate keys for "artifacts"; provide each key once in lowercase`, ci+1)
		}
		if !hasArts {
			continue
		}
		var artifactsRaw []json.RawMessage
		if err := json.Unmarshal(rawArtifacts, &artifactsRaw); err != nil || len(artifactsRaw) == 0 {
			continue
		}
		critNum := ci + 1
		if _, rawNum, numConflict, hasNum := findFoldField(crit, "number"); !numConflict && hasNum {
			var n int
			if json.Unmarshal(rawNum, &n) == nil && n > 0 {
				critNum = n
			}
		}
		artChanged := false
		for aj, artBytes := range artifactsRaw {
			art, artIsObj, artErr := decodeJSONObjectFields(artBytes)
			if artErr != nil || !artIsObj {
				continue
			}
			_, rawKind, kindConflict, hasKind := findFoldField(art, "kind")
			if kindConflict {
				return nil, fmt.Errorf(`criteria[%d].artifacts[%d]: conflicting duplicate keys for "kind"; provide each key once in lowercase`, critNum, aj)
			}
			var kind string
			if hasKind {
				_ = json.Unmarshal(rawKind, &kind)
			}
			kind = strings.ToLower(strings.TrimSpace(kind))
			if kind != "file" && kind != "image" {
				continue
			}
			loc := fmt.Sprintf("criteria[%d].artifacts[%d] (%s)", critNum, aj, kind)
			pathIdx, rawPath, pathConflict, hasPath := findFoldField(art, "path")
			if pathConflict {
				return nil, fmt.Errorf(`%s: conflicting duplicate keys for "path"; provide each key once in lowercase`, loc)
			}
			_, rawMachine, machineConflict, hasMachine := findFoldField(art, "machine_id")
			if machineConflict {
				return nil, fmt.Errorf(`%s: conflicting duplicate keys for "machine_id"; provide each key once in lowercase`, loc)
			}
			var pathStr, machineID string
			if !hasPath || json.Unmarshal(rawPath, &pathStr) != nil {
				continue
			}
			if hasMachine && !isNull(rawMachine) {
				if json.Unmarshal(rawMachine, &machineID) != nil {
					continue
				}
			}
			// Only inspect implicit local-machine relative paths; explicit machine_id (remote or same)
			// always requires an absolute path on the hub, and already-absolute paths stay untouched.
			if strings.TrimSpace(machineID) != "" || proto.NodeAbs(pathStr) {
				continue
			}
			resolved, err := resolveLocalArtifactPath(cwd, pathStr, loc)
			if err != nil {
				return nil, err
			}
			if resolved != "" && resolved != pathStr {
				encoded, err := json.Marshal(resolved)
				if err != nil {
					continue
				}
				art[pathIdx].val = encoded
				reEncodedArt, err := marshalJSONObjectFields(art)
				if err != nil {
					continue
				}
				artifactsRaw[aj] = reEncodedArt
				artChanged = true
			}
		}
		if artChanged {
			encodedArts, err := json.Marshal(artifactsRaw)
			if err != nil {
				continue
			}
			crit[artsIdx].val = encodedArts
			reEncodedCrit, err := marshalJSONObjectFields(crit)
			if err != nil {
				continue
			}
			criteriaRaw[ci] = reEncodedCrit
			changed = true
		}
	}
	if !changed {
		return args, nil
	}
	encodedCriteria, err := json.Marshal(criteriaRaw)
	if err != nil {
		return args, nil
	}
	top[criteriaIdx].val = encodedCriteria
	out, err := marshalJSONObjectFields(top)
	if err != nil {
		return args, nil
	}
	return out, nil
}

func decodeJSONObjectFields(raw json.RawMessage) ([]jsonField, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, false, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false, nil
	}
	var fields []jsonField
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false, fmt.Errorf("expected string key")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false, err
		}
		fields = append(fields, jsonField{key: key, val: val})
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, false, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, false, fmt.Errorf("expected closing brace")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false, fmt.Errorf("unexpected trailing token")
	}
	return fields, true, nil
}

func marshalJSONObjectFields(fields []jsonField) (json.RawMessage, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		encodedKey, err := json.Marshal(f.key)
		if err != nil {
			return nil, err
		}
		buf.Write(encodedKey)
		buf.WriteByte(':')
		buf.Write(f.val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func findFoldField(fields []jsonField, target string) (idx int, raw json.RawMessage, conflict bool, found bool) {
	idx = -1
	for i, f := range fields {
		if strings.EqualFold(f.key, target) {
			if idx >= 0 {
				return -1, nil, true, true
			}
			idx = i
			raw = f.val
		}
	}
	return idx, raw, false, idx >= 0
}

func resolveLocalArtifactPath(cwd, rawPath, loc string) (string, error) {
	if hasControlChar(rawPath) {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (control characters are not allowed; for example, "/tmp/report.png")`, loc)
	}
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "~") || (len(p) >= 2 && p[1] == ':') {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
	}
	if !proto.WindowsPath(cwd) && strings.Contains(p, `\`) {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
	}
	normalized := p
	if proto.WindowsPath(cwd) {
		normalized = strings.ReplaceAll(normalized, `\`, "/")
	}
	var segs []string
	for _, seg := range strings.Split(normalized, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
		default:
			segs = append(segs, seg)
		}
	}
	if len(segs) == 0 {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
	}
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "", nil
	}
	if !filepath.IsAbs(cwd) || isLocalRootDir(cwd) {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths cannot be resolved against a root or non-absolute workspace; pass a full path such as "/tmp/report.png")`, loc)
	}
	realRoot, err := filepath.EvalSymlinks(cwd)
	if err != nil || isLocalRootDir(realRoot) {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (workspace directory could not be verified as a non-root directory; pass a full path such as "/tmp/report.png")`, loc)
	}
	cur := realRoot
	exists := true
	for i, seg := range segs {
		cur = filepath.Join(cur, seg)
		st, lerr := os.Lstat(cur)
		if errors.Is(lerr, fs.ErrNotExist) {
			exists = false
			break
		}
		if lerr != nil {
			return "", fmt.Errorf(`%s: relative path could not be verified inside the workspace; pass an absolute file path in "path"`, loc)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			realComp, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", fmt.Errorf(`%s: relative path traverses an unresolvable symlink; pass a valid absolute path inside the workspace`, loc)
			}
			isFinal := i == len(segs)-1
			if !insideDir(realRoot, realComp) && (isFinal || filepath.Clean(realComp) != filepath.Clean(realRoot)) {
				return "", fmt.Errorf(`%s: relative path resolves through a symlink outside the workspace; pass a valid absolute path inside the workspace`, loc)
			}
		}
	}
	if !exists {
		return "", nil
	}
	realFinal, err := filepath.EvalSymlinks(cur)
	if err != nil || !insideDir(realRoot, realFinal) {
		return "", fmt.Errorf(`%s: relative path resolves through a symlink outside the workspace; pass a valid absolute path inside the workspace`, loc)
	}
	return realFinal, nil
}

func hasControlChar(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isLocalRootDir(dir string) bool {
	clean := filepath.Clean(strings.TrimSpace(dir))
	return clean == "" || clean == "." || filepath.Dir(clean) == clean
}
