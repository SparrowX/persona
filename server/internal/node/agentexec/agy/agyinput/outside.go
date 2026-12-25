package agyinput

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// ServerTokenEnv is the variable agy's language server reads the CSRF token it asks for from.
const ServerTokenEnv = "ANTIGRAVITY_SERVER_CSRF_TOKEN"

// OutsideListTTL is how long the session list reuses a scan of outside agy processes (a send always scans afresh).
const OutsideListTTL = 5 * time.Second

var serverTokenRe = lazyre.New(`(?:^|[\x00\s])` + ServerTokenEnv + `=([^\x00\s]+)`)

// ReadServerToken reads ServerTokenEnv from pid's environment as it was started.
func ReadServerToken(ctx context.Context, pid int) string {
	if m := serverTokenRe.FindSubmatch(procEnviron(ctx, pid)); m != nil {
		return string(m[1])
	}
	return ""
}

// procEnviron is pid's environment as it was started: /proc/<pid>/environ on Linux, ps -E on macOS (the command line
// comes first there). Only the same user's processes answer.
func procEnviron(ctx context.Context, pid int) []byte {
	if runtime.GOOS == "linux" {
		env, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		return env
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	env, _ := exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return env
}

// probeLSHealth: addr answers agy's language server health check over plain HTTP (its other port speaks HTTPS).
// No token goes with it.
func probeLSHealth(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return false
	}
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// AgyTerminalEnv is env for `personad agy`: agy started with a fresh random token for its language server, unless env
// names a non-empty one already (an agy started from another one's terminal keeps it). Empty or whitespace-only entries
// are stripped so an exported blank variable does not leave agy unreachable from the phone.
func AgyTerminalEnv(env []string, token string) []string {
	prefix := ServerTokenEnv + "="
	out := make([]string, 0, len(env)+1)
	kept := false
	for _, kv := range env {
		if val, ok := strings.CutPrefix(kv, prefix); ok {
			if strings.TrimSpace(val) == "" {
				continue
			}
			kept = true
		}
		out = append(out, kv)
	}
	if !kept && token != "" {
		out = append(out, prefix+token)
	}
	return out
}

// OutsideHolder is an agy process started with a token of its own: its pid and the token.
type OutsideHolder = outsideHolder

type outsideHolder struct {
	PID   int
	Token string
}

// OutsideProc is a process-table entry needed to match outside agy terminals.
type OutsideProc = outsideProc

type outsideProc struct {
	PPID int
	Cmd  string
}

// OutsideListener is a listening TCP socket owned by a process.
type OutsideListener = outsideListener

type outsideListener struct {
	PID  int
	Addr string
	Port int
}

// OutsideHoldersPorts supplies the process, token, presence, and brain-open boundaries for OutsideHolders.
type OutsideHoldersPorts = outsideHoldersPorts

type outsideHoldersPorts struct {
	Agent       string
	SelfPID     int
	ListProcs   func(ctx context.Context) (map[int]OutsideProc, error)
	ServerToken func(ctx context.Context, pid int) string
	PresenceOf  func(ctx context.Context, pid int) string
	BrainOpen   func() (map[string][]int, bool)
}

func outsideProcUnder(procs map[int]OutsideProc, pid, ancestor int) bool {
	for range 64 {
		p, ok := procs[pid]
		if !ok || p.PPID <= 1 {
			return false
		}
		if p.PPID == ancestor {
			return true
		}
		pid = p.PPID
	}
	return false
}

// OutsideHolders scans the agy processes started with a token of their own, by the conversation whose presence lock
// each holds (or, holding none, its only open brain directory). A conversation two of them claim, or that another agy
// has open as well, is left out: which one shows it cannot be told, and a message would fork it.
func OutsideHolders(ctx context.Context, p OutsideHoldersPorts) map[string]OutsideHolder {
	procs, err := p.ListProcs(ctx)
	if err != nil {
		return nil
	}
	out, twice := map[string]OutsideHolder{}, map[string]bool{}
	for pid, proc := range procs {
		if proc.Cmd != p.Agent || outsideProcUnder(procs, pid, p.SelfPID) || ctx.Err() != nil {
			continue
		}
		token := p.ServerToken(ctx, pid)
		if token == "" {
			continue
		}
		conversation := p.PresenceOf(ctx, pid)
		if conversation == "" {
			continue
		}
		if _, seen := out[conversation]; seen {
			twice[conversation] = true
		}
		out[conversation] = OutsideHolder{PID: pid, Token: token}
	}
	for conversation := range twice {
		delete(out, conversation)
	}
	if len(out) == 0 {
		return out
	}
	open, ok := p.BrainOpen()
	if !ok {
		return nil
	}
	for conversation, h := range out {
		for _, pid := range open[conversation] {
			if pid != h.PID {
				delete(out, conversation)
				break
			}
		}
	}
	return out
}

// OutsideLS resolves the loopback language server of the outside agy terminal holding conversation.
func OutsideLS(ctx context.Context, conversation string, p OutsideHoldersPorts,
	listeners func(context.Context, int) []OutsideListener,
	isLoopback func(string) bool,
	healthy func(context.Context, string) bool) (LS, bool) {
	h, ok := OutsideHolders(ctx, p)[conversation]
	if !ok {
		return LS{}, false
	}
	if healthy == nil {
		healthy = probeLSHealth
	}
	for _, l := range listeners(ctx, h.PID) {
		if l.PID != h.PID {
			continue
		}
		addr := net.JoinHostPort(l.Addr, strconv.Itoa(l.Port))
		if isLoopback(addr) && healthy(ctx, addr) {
			return NewLS(addr, h.Token), true
		}
	}
	return LS{}, false
}

// OutsideCache keeps the last outside-holder scan for the session list, which is published often.
// The zero value is ready to use.
type OutsideCache struct {
	mu   sync.Mutex
	at   time.Time
	scan map[string]OutsideHolder
}

// Seed sets the cached scan timestamp and map, used by tests to bypass process probing.
func (c *OutsideCache) Seed(at time.Time, scan map[string]OutsideHolder) {
	c.mu.Lock()
	c.at, c.scan = at, scan
	c.mu.Unlock()
}

// expire clears the cached timestamp while retaining the last whole scan until refreshed.
func (c *OutsideCache) expire() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

// Reachable reports whether conversation is held by a reachable outside agy terminal, reusing the cached scan for ttl
// and preserving the last whole scan whenever a refresh fails or times out.
func (c *OutsideCache) Reachable(conversation string, now time.Time, ttl, probeTimeout time.Duration, scanFn func(context.Context) map[string]OutsideHolder) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || now.Sub(c.at) > ttl {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		scan := scanFn(ctx)
		if scan != nil && ctx.Err() == nil { // a failed or timed-out scan keeps the last whole one
			c.scan = scan
		}
		c.at = now
		cancel()
	}
	_, ok := c.scan[conversation]
	return ok
}
