package hubconn

// The picked Mac's display name. The package stores only the machine id in its configuration (the same
// config.machines[0] the built-in extension carried); the status words need the Mac's name ("<name> 上的「信息」"),
// which the hub's GET /api/v1/machines returns to an extension token granted the machines.read scope. The name is
// cached for ten minutes per id; on any failure — no URL/token, a transport error, a non-2xx answer, a body that
// does not decode or an id absent from the list — the id itself is used, so status text always has something to say.
// The response body is never logged: it carries the owner's computer inventory, and this program logs nothing.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// machineNameTTL is how long a resolved name is reused before asking the hub again.
const machineNameTTL = 10 * time.Minute

// rejectRedirects is the CheckRedirect policy for the hub machines client: a 3xx answer is returned to the
// caller untouched instead of being followed. Every machines request carries the hub Bearer token, and Go's
// default redirect handling replays Authorization onto the redirect target when the host name matches even
// across ports (two local httptest listeners are exactly that case), which would leak the token. The caller
// treats the returned 3xx status as a non-2xx failure and closes the response body.
func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// HTTPDoer is the subset of *http.Client the namer needs (tests inject an httptest client or a fake).
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// MachineNamer resolves machine ids to display names through the hub's machines API.
type MachineNamer struct {
	baseURL string
	token   string
	doer    HTTPDoer
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]machineNameEntry
}

type machineNameEntry struct {
	name string
	at   time.Time
}

// NamerOption configures a MachineNamer.
type NamerOption func(*MachineNamer)

// WithNamerHTTPClient replaces the HTTP client (tests).
func WithNamerHTTPClient(doer HTTPDoer) NamerOption {
	return func(n *MachineNamer) {
		if doer != nil {
			n.doer = doer
		}
	}
}

// WithNamerClock injects the clock (tests).
func WithNamerClock(now func() time.Time) NamerOption {
	return func(n *MachineNamer) {
		if now != nil {
			n.now = now
		}
	}
}

// NewMachineNamer builds the namer for the hub URL and scoped token delivered in initialize (or the environment,
// which the caller resolves before). An empty URL or token makes every Resolve fall back to the id without a request.
func NewMachineNamer(baseURL, token string, opts ...NamerOption) *MachineNamer {
	n := &MachineNamer{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		doer:    &http.Client{Timeout: 10 * time.Second, CheckRedirect: rejectRedirects},
		now:     time.Now,
		cache:   map[string]machineNameEntry{},
	}
	for _, opt := range opts {
		opt(n)
	}
	return n
}

// Name returns the cached display name for id when a fresh entry exists, otherwise the id. It never performs I/O;
// Check calls Resolve first so the cache is warm for Status's account/via words.
func (n *MachineNamer) Name(id string) string {
	if id == "" {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if e, ok := n.cache[id]; ok && n.now().Sub(e.at) < machineNameTTL && e.name != "" {
		return e.name
	}
	return id
}

// Resolve asks the hub for the machine list, matches id and caches its name. Every failure falls back to id; the
// returned name is also what Name reports until the next refresh.
func (n *MachineNamer) Resolve(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	if name := n.cachedFresh(id); name != "" {
		return name
	}
	if n.baseURL == "" || n.token == "" {
		return id
	}
	name, err := n.fetchName(ctx, id)
	if err != nil || strings.TrimSpace(name) == "" {
		return id
	}
	n.mu.Lock()
	n.cache[id] = machineNameEntry{name: name, at: n.now()}
	n.mu.Unlock()
	return name
}

func (n *MachineNamer) cachedFresh(id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if e, ok := n.cache[id]; ok && n.now().Sub(e.at) < machineNameTTL && e.name != "" {
		return e.name
	}
	return ""
}

// machinesResponse is the subset of GET /api/v1/machines the namer reads: {"machines":[{"id","name",…}]}.
type machinesResponse struct {
	Machines []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"machines"`
}

// fetchName asks the hub machines API once. It returns the matching display name; an empty name with a nil
// error means the id is absent from the list. Every transport, non-2xx (including an un-followed 3xx) or decode
// failure is returned as an error so callers and tests can see why the lookup failed. The error text carries
// only the status code or transport URL: the Bearer token lives in the request header and is never formatted
// into an error.
func (n *MachineNamer) fetchName(ctx context.Context, id string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.baseURL+"/api/v1/machines", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set("Accept", "application/json")
	resp, err := n.doer.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("hub machines API returned status %d", resp.StatusCode)
	}
	var list machinesResponse
	// Decode with a bounded body: the machines list is small, and a misbehaving hub must not grow memory.
	dec := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20))
	if err := dec.Decode(&list); err != nil {
		return "", err
	}
	for _, m := range list.Machines {
		if m.ID == id {
			return m.Name, nil
		}
	}
	return "", nil
}
