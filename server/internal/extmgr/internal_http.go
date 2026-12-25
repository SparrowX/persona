package extmgr

import (
	"context"
	"net/http"
)

type internalHTTPKey struct{}

type internalHTTP struct {
	header http.Header
}

// ServeInternalHTTP forwards one host-originated request to the exact enabled installation selected by installationID.
// path is the installation-private HTTP path, including its prefix. The caller supplies only explicit protocol metadata
// in header and an allowlisted query on r; no client identity or arbitrary end-to-end header is inherited.
func (h *Manager) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, installationID, path string, header http.Header) error {
	slot, err := h.BuiltinInstallation(r.Context(), installationID)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return err
	}
	return slot.dispatchInternalHTTP(w, r, path, header)
}

func (slot Installation) dispatchInternalHTTP(w http.ResponseWriter, r *http.Request, path string, header http.Header) error {
	ctx := withPrincipal(r.Context(), principal{Role: roleFull})
	internal := internalHTTP{header: header.Clone()}
	ctx = context.WithValue(ctx, internalHTTPKey{}, internal)
	out := r.Clone(ctx)
	out.URL.Path = path
	out.URL.RawPath = ""
	out.RequestURI = path
	out.Header = internal.header.Clone()

	status := &internalHTTPStatusWriter{ResponseWriter: w}
	err := slot.dispatch(status, out, path)
	if err != nil && !status.wrote {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
	}
	return err
}

type internalHTTPStatusWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *internalHTTPStatusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *internalHTTPStatusWriter) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the underlying flusher.
func (w *internalHTTPStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
