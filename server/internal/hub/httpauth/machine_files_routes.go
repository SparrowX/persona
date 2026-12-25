package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/hub/files/servemime"
	"github.com/nwverse/persona/server/internal/proto"
)

// Human-only machine file browser endpoints (Phase 6A read-only + Phase 6B write/upload). Every
// route requires full credentials (no extension scope) and exposes zero AI MCP tools. The root
// keeps machine resolution, the node RPC, the node-outdated/error mapping and the machine-away
// classification; this file owns registration, query/body validation, the typed request records,
// response orchestration, chunked transfer and the response headers, at the same
// register(h.fileRoutes, h.machineFileRoutes, h.gitRoutes) call point in http.go.

// MachineFiles is the root adapter for one resolved machine for the file browser routes.
type MachineFiles = machineFiles

type machineFiles struct {
	// ID is the canonical machine id used in the hub request log lines.
	ID string
	// Call runs one node RPC bound to the resolved machine.
	Call func(ctx context.Context, method string, params any, out any) error
	// Await waits for the machine to become reachable again after a chunk read failed.
	Await func(ctx context.Context, pause time.Duration, until time.Time) bool
}

// MachineFilesDeps binds the machine file routes to the hub root. The root supplies every
// collaborator as a narrow function port. Exported alias over the unexported record keeps the
// application layer at zero app-exported-record growth.
type MachineFilesDeps = machineFilesDeps

type machineFilesDeps struct {
	// WithMachine runs fn after the root's unknown-machine and response-writer preparation,
	// handing it the machine-bound adapter.
	WithMachine func(fn func(w http.ResponseWriter, r *http.Request, machine MachineFiles)) http.HandlerFunc
	// CallErr maps a node/RPC failure through the root's outdated-file check and error mapping.
	CallErr func(w http.ResponseWriter, r *http.Request, err error)
	// WriteLimit writes a 413 code body carrying the upload/edit byte limit, with the same
	// JSON shape as the root's writeCode helper.
	WriteLimit func(w http.ResponseWriter, status int, code, msg string, limit int64)
	// NodeAway reports whether a chunk read failed because the machine's node or manager went away.
	NodeAway func(err error) bool
	// Logf writes the hub request log line after an aborted download or completed upload.
	Logf func(format string, args ...any)
}

// RegisterMachineFileRoutes mounts the ten machine file routes on the protected app api mux, at
// the same point in registerAPIRoutes as the old h.machineFileRoutes registrar.
func RegisterMachineFileRoutes(api *http.ServeMux, d MachineFilesDeps) {
	api.HandleFunc("GET /api/v1/machines/{mid}/files/roots", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileRoots(w, r, d, m)
	}))
	api.HandleFunc("GET /api/v1/machines/{mid}/files/list", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileList(w, r, d, m)
	}))
	api.HandleFunc("GET /api/v1/machines/{mid}/files/preview", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFilePreview(w, r, d, m)
	}))
	api.HandleFunc("GET /api/v1/machines/{mid}/files/tail", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileTail(w, r, d, m)
	}))
	api.HandleFunc("GET /api/v1/machines/{mid}/files/download", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileDownload(w, r, d, m)
	}))
	api.HandleFunc("PUT /api/v1/machines/{mid}/files/content", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileWrite(w, r, d, m)
	}))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/create", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileCreate(w, r, d, m)
	}))
	api.HandleFunc("PATCH /api/v1/machines/{mid}/files/entry", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileRename(w, r, d, m)
	}))
	api.HandleFunc("DELETE /api/v1/machines/{mid}/files/entry", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileDelete(w, r, d, m)
	}))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/upload", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachineFiles) {
		machineFileUpload(w, r, d, m)
	}))
}

func machineFileRoots(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileRootsResponse
	// json.RawMessage("{}") marshals to the same empty object as the previous empty parameter map.
	if err := m.Call(ctx, proto.MethodMachineFilesRoots, json.RawMessage("{}"), &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func machineFileList(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	q := r.URL.Query()
	req := proto.MachineFileListRequest{
		Path:  q.Get("path"),
		Root:  q.Get("root"),
		Limit: atoi(q.Get("limit")),
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileListResponse
	if err := m.Call(ctx, proto.MethodMachineFilesList, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func machineFilePreview(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	q := r.URL.Query()
	req := proto.MachineFilePreviewRequest{
		Path:     q.Get("path"),
		Root:     q.Get("root"),
		MaxBytes: atoi(q.Get("max_bytes")),
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFilePreviewResponse
	if err := m.Call(ctx, proto.MethodMachineFilesPreview, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func machineFileTail(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	q := r.URL.Query()
	req := proto.MachineFileTailRequest{
		Path:     q.Get("path"),
		Root:     q.Get("root"),
		Lines:    atoi(q.Get("lines")),
		MaxBytes: atoi(q.Get("max_bytes")),
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileTailResponse
	if err := m.Call(ctx, proto.MethodMachineFilesTail, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

// machineFileDownload streams a single regular file chunk-by-chunk over HTTP without buffering the whole file in memory.
func machineFileDownload(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	q := r.URL.Query()
	req := proto.MachineFileChunkRequest{
		Path: q.Get("path"),
		Root: q.Get("root"),
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	fetch := func(p proto.MachineFileChunkRequest) (*proto.MachineFileChunkResponse, error) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		var out proto.MachineFileChunkResponse
		if err := m.Call(ctx, proto.MethodMachineFilesChunk, p, &out); err != nil {
			return nil, err
		}
		return &out, nil
	}

	info, err := fetch(req)
	if err != nil {
		d.CallErr(w, r, err)
		return
	}
	if info.Size < 0 || info.Revision == "" {
		writeErr(w, http.StatusBadGateway, errors.New("invalid file metadata"))
		return
	}
	req.Path = info.Path
	req.Revision = info.Revision

	contentType, mediaType := servemime.ContentType(info.Mime)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", fmt.Sprintf("%q", info.Revision))
	disposition := "attachment"
	if q.Get("inline") == "1" && servemime.Inline(mediaType) {
		disposition = "inline"
	}
	w.Header().Set("Content-Disposition", servemime.Disposition(disposition, info.Name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Chrome refuses to render an inline PDF inside a sandboxed response; keep sandbox for all other responses.
	if disposition != "inline" || contentType != "application/pdf" {
		w.Header().Set("Content-Security-Policy", "sandbox")
	}

	reader := &machineFileStreamReader{
		fetch:   fetch,
		away:    d.NodeAway,
		request: req,
		size:    info.Size,
		back:    func(pause time.Duration, until time.Time) bool { return m.Await(r.Context(), pause, until) },
	}
	http.ServeContent(w, r, info.Name, info.ModTime, reader)
	if failed := reader.failed.Load(); failed != nil {
		if r.Context().Err() == nil {
			d.Logf("[%s] machine file download from %s aborted at byte %d of %d: %v",
				w.Header().Get("X-Request-Id"), m.ID, failed.at, info.Size, failed.err)
		}
		panic(http.ErrAbortHandler)
	}
}

// A download waits this long for the machine to come back when its node's connection drops mid-file,
// counted from the read that failed; then it is aborted. The values mirror the hub root's download
// retry window for file routes.
var (
	machineFileDownloadRetryWindow = 30 * time.Second
	machineFileDownloadRetryPoll   = 250 * time.Millisecond // how often a waiting download looks whether the machine is back
	machineFileDownloadRetryMax    = 2 * time.Second        // the longest pause between two tries of the same read
)

type machineFileReadFailure struct {
	at  int64
	err error
}

type machineFileStreamReader struct {
	fetch   func(proto.MachineFileChunkRequest) (*proto.MachineFileChunkResponse, error)
	away    func(error) bool
	back    func(pause time.Duration, until time.Time) bool
	request proto.MachineFileChunkRequest
	size    int64
	pos     int64
	buf     []byte
	failed  atomic.Pointer[machineFileReadFailure]
}

func (f *machineFileStreamReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if f.pos >= f.size {
		return 0, io.EOF
	}
	if len(f.buf) == 0 {
		q := f.request
		q.Offset = f.pos
		q.Length = int(min(int64(proto.MachineFileDownloadChunkBytes), f.size-f.pos))
		chunk, err := f.readChunk(q)
		if err == nil && (chunk.Offset != q.Offset || chunk.Size != f.size || chunk.Revision != q.Revision || len(chunk.Data) != q.Length) {
			err = errors.New("file chunk does not match the download")
		}
		if err != nil {
			f.failed.Store(&machineFileReadFailure{at: q.Offset, err: err})
			return 0, err
		}
		f.buf = chunk.Data
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	f.pos += int64(n)
	return n, nil
}

func (f *machineFileStreamReader) readChunk(q proto.MachineFileChunkRequest) (*proto.MachineFileChunkResponse, error) {
	var until time.Time
	pause := machineFileDownloadRetryPoll
	for {
		c, err := f.fetch(q)
		if err == nil || f.back == nil || !f.away(err) {
			return c, err
		}
		if until.IsZero() {
			until = time.Now().Add(machineFileDownloadRetryWindow)
		}
		if !f.back(pause, until) {
			return nil, err
		}
		pause = min(2*pause, machineFileDownloadRetryMax)
	}
}

func (f *machineFileStreamReader) Seek(offset int64, whence int) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = f.pos + offset
	case io.SeekEnd:
		target = f.size + offset
	default:
		return 0, errors.New("invalid seek origin")
	}
	if target < 0 || target > f.size {
		return 0, errors.New("seek outside the file")
	}
	if target != f.pos {
		f.pos, f.buf = target, nil
	}
	return f.pos, nil
}

const maxMachineFileJSONWriteBody = proto.MachineFileEditMaxBytes*2 + (64 << 10)

type machineFileWriteHTTPBody struct {
	Path             string    `json:"path"`
	Root             string    `json:"root,omitempty"`
	Text             *string   `json:"text"`
	ExpectedMtime    time.Time `json:"expected_mtime"`
	ExpectedSHA256   string    `json:"expected_sha256"`
	ExpectedRevision string    `json:"expected_revision,omitempty"`
	ConfirmSensitive bool      `json:"confirm_sensitive,omitempty"`
}

func machineFileWrite(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	var body machineFileWriteHTTPBody
	if err := decodeJSONBody(w, r, &body, maxMachineFileJSONWriteBody); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	if strings.TrimSpace(body.Path) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	if body.Text == nil {
		writeErr(w, http.StatusBadRequest, errors.New("text is required"))
		return
	}
	if len(*body.Text) > proto.MachineFileEditMaxBytes {
		d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Sprintf("text exceeds maximum editable size (%d bytes)", proto.MachineFileEditMaxBytes),
			proto.MachineFileEditMaxBytes)
		return
	}
	if body.ExpectedMtime.IsZero() || strings.TrimSpace(body.ExpectedSHA256) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("expected_mtime and expected_sha256 are required"))
		return
	}
	req := proto.MachineFileWriteRequest{
		Path:             body.Path,
		Root:             body.Root,
		Text:             *body.Text,
		ExpectedMtime:    body.ExpectedMtime,
		ExpectedSHA256:   body.ExpectedSHA256,
		ExpectedRevision: body.ExpectedRevision,
		ConfirmSensitive: body.ConfirmSensitive,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileWriteResponse
	if err := m.Call(ctx, proto.MethodMachineFilesWrite, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func machineFileCreate(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	var req proto.MachineFileCreateRequest
	if err := decodeJSONBody(w, r, &req, maxMachineFileJSONWriteBody); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	if strings.TrimSpace(req.Dir) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("dir is required"))
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	if req.Kind != proto.MachineFileCreateKindFile && req.Kind != proto.MachineFileCreateKindDir {
		writeErr(w, http.StatusBadRequest, errors.New("kind must be 'file' or 'dir'"))
		return
	}
	if len(req.Text) > proto.MachineFileEditMaxBytes {
		d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Sprintf("text exceeds maximum editable size (%d bytes)", proto.MachineFileEditMaxBytes),
			proto.MachineFileEditMaxBytes)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileCreateResponse
	if err := m.Call(ctx, proto.MethodMachineFilesCreate, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func machineFileRename(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	var req proto.MachineFileRenameRequest
	if err := decodeJSONBody(w, r, &req, 64<<10); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	if strings.TrimSpace(req.Path) == "" || strings.TrimSpace(req.DestPath) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("path and dest_path are required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileRenameResponse
	if err := m.Call(ctx, proto.MethodMachineFilesRename, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func machineFileDelete(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	var req proto.MachineFileDeleteRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(w, r, &req, 64<<10); err != nil && !errors.Is(err, io.EOF) {
			writeBodyErr(w, err, err)
			return
		}
	}
	q := r.URL.Query()
	if strings.TrimSpace(req.Path) == "" {
		req.Path = q.Get("path")
	}
	if strings.TrimSpace(req.Root) == "" {
		req.Root = q.Get("root")
	}
	if !req.ConfirmSensitive && queryBool(q.Get("confirm_sensitive")) {
		req.ConfirmSensitive = true
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var out proto.MachineFileDeleteResponse
	if err := m.Call(ctx, proto.MethodMachineFilesDelete, req, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func queryBool(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "1" || v == "true" || v == "yes"
}

// atoi parses digits only, matching the hub root helper: any non-digit character yields 0.
func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// bodyTooLarge reports whether err is decodeJSONBody's over-the-limit error. It mirrors the
// hub root helper.
func bodyTooLarge(err error) bool {
	var tooLarge *http.MaxBytesError
	return errors.As(err, &tooLarge)
}

// machineFileUpload streams a raw HTTP request body chunk-by-chunk into the target directory on the Node
// without buffering the whole file in Hub or Node memory, cleaning up partial temp files on abort/disconnect/error.
func machineFileUpload(w http.ResponseWriter, r *http.Request, d MachineFilesDeps, m MachineFiles) {
	q := r.URL.Query()
	dir := strings.TrimSpace(q.Get("dir"))
	name := strings.TrimSpace(q.Get("name"))
	if dir == "" || name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("dir and name are required"))
		return
	}
	size := r.ContentLength
	if size > proto.MachineFileUploadMaxBytes {
		d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Sprintf("file exceeds maximum upload size (%d bytes)", proto.MachineFileUploadMaxBytes),
			proto.MachineFileUploadMaxBytes)
		return
	}

	ctx := r.Context()
	step := func(method string, params, out any) error {
		c, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		return m.Call(c, method, params, out)
	}

	beginReq := proto.MachineFileUploadBeginRequest{
		Dir:              dir,
		Name:             name,
		Root:             q.Get("root"),
		Size:             size,
		Overwrite:        queryBool(q.Get("overwrite")),
		ConfirmSensitive: queryBool(q.Get("confirm_sensitive")),
	}
	var begin proto.MachineFileUploadBeginResponse
	if err := step(proto.MethodMachineFilesUploadBegin, beginReq, &begin); err != nil {
		d.CallErr(w, r, err)
		return
	}

	done := false
	defer func() {
		if !done && begin.UploadID != "" {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = m.Call(c, proto.MethodMachineFilesUploadAbort, proto.MachineFileUploadAbortRequest{UploadID: begin.UploadID}, nil)
		}
	}()

	maxBytes := int64(proto.MachineFileUploadMaxBytes)
	if begin.MaxBytes > 0 && begin.MaxBytes < maxBytes {
		maxBytes = begin.MaxBytes
	}
	if size > maxBytes {
		d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Sprintf("file exceeds maximum upload size (%d bytes)", maxBytes),
			maxBytes)
		return
	}

	chunkBytes := proto.MachineFileUploadChunkBytes
	if begin.ChunkBytes > 0 && begin.ChunkBytes < chunkBytes {
		chunkBytes = begin.ChunkBytes
	}

	// Allow reading 1 byte past maxBytes so chunked or under-reported bodies exceeding the cap
	// are always detected as oversized (413) instead of silently truncated at maxBytes.
	body := http.MaxBytesReader(w, r.Body, maxBytes+1)
	buf := make([]byte, chunkBytes)
	var off int64
	for {
		n, err := io.ReadFull(body, buf)
		if n > 0 {
			if off+int64(n) > maxBytes {
				d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
					fmt.Sprintf("upload exceeds maximum size (%d bytes)", maxBytes),
					maxBytes)
				return
			}
			if size >= 0 && off+int64(n) > size {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("upload exceeded declared size (%d bytes)", size))
				return
			}
			chunkReq := proto.MachineFileUploadChunkRequest{
				UploadID: begin.UploadID,
				Offset:   off,
				Data:     buf[:n],
			}
			if cerr := step(proto.MethodMachineFilesUploadChunk, chunkReq, nil); cerr != nil {
				d.CallErr(w, r, cerr)
				return
			}
			off += int64(n)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			if bodyTooLarge(err) {
				d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
					fmt.Sprintf("upload exceeds maximum size (%d bytes)", maxBytes),
					maxBytes)
				return
			}
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	if size < 0 {
		// Probe 1 trailing byte so chunked bodies ending right on a chunk/cap boundary cannot sneak past maxBytes.
		var probe [1]byte
		pn, perr := body.Read(probe[:])
		if pn > 0 || bodyTooLarge(perr) {
			d.WriteLimit(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
				fmt.Sprintf("upload exceeds maximum size (%d bytes)", maxBytes),
				maxBytes)
			return
		}
		if perr != nil && !errors.Is(perr, io.EOF) {
			writeErr(w, http.StatusBadRequest, perr)
			return
		}
	} else if off != size {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("upload cut short: %d of %d bytes", off, size))
		return
	}

	var out proto.MachineFileUploadEndResponse
	if err := step(proto.MethodMachineFilesUploadEnd, proto.MachineFileUploadEndRequest{UploadID: begin.UploadID}, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	done = true
	d.Logf("[%s] machine file uploaded: %s (%d bytes)", m.ID, out.Entry.Path, out.Size)
	writeJSON(w, out)
}
