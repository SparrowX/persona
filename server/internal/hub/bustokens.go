package hub

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Bus token identifiers are distinct from device credentials. The creation and revocation handlers live in bus.go.
const busTokenPrefix = "jb_"

var busManagerID = lazyre.New(`^[a-z][a-z0-9-]{0,31}$`)

const peerTokenPath = "/api/v1/admin/cli/bus-token"

// peerTokenRequest/peerTokenResult are the wire records owned by hub/httpauth; the root CLI client posts and
// decodes the same type aliases.
type peerTokenRequest = httpauth.PeerTokenRequest

type peerTokenResult = httpauth.PeerTokenResult

type busTokenRotator interface {
	RotateBusIdentity(context.Context, db.BusIdentity, string) (bool, error)
}

// ValidPeerTokenID reports whether the ID can be used for a component or carrier token.
func ValidPeerTokenID(id string) bool {
	return id != assistantwire.AssistantID && busManagerID.MatchString(id)
}

// PeerToken issues or rotates the credential for a component or carrier from the local Hub configuration.
func PeerToken(ctx context.Context, role, id, name string, out io.Writer) error {
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	req := peerTokenRequest{Role: role, ID: id, Name: name}
	if err := validatePeerTokenRequest(req, cfg); err != nil {
		return err
	}
	var res peerTokenResult
	err = cfg.adminCall(ctx, http.MethodPost, peerTokenPath, req, &res)
	if errors.Is(err, errHubNotRunning) {
		res.Token, err = issueOfflinePeerToken(ctx, cfg, req)
	}
	if err != nil {
		return err
	}
	if res.Token == "" {
		return errors.New("hub returned an empty bus token")
	}
	_, err = fmt.Fprintln(out, res.Token)
	return err
}

func validatePeerTokenRequest(req peerTokenRequest, cfg *Config) error {
	if !ValidPeerTokenID(req.ID) || req.Role != bus.RoleComponent && req.Role != bus.RoleManager {
		return errors.New("invalid peer bus identity")
	}
	if req.Role == bus.RoleComponent {
		if field := cfg.fixedManagerRole(req.ID); field != "" {
			return fmt.Errorf("%s %q requires a manager identity", field, req.ID)
		}
	}
	return nil
}

func issueOfflinePeerToken(ctx context.Context, cfg *Config, req peerTokenRequest) (string, error) {
	if cfg.DatabaseURL == "" {
		return "", errors.New("hub.json has no database_url")
	}
	database, err := db.Open(ctx, cfg.DatabaseURL, db.HubSet, db.WithMaxConns(1))
	if err != nil {
		return "", err
	}
	defer database.Close()
	return rotatePeerToken(ctx, database, req)
}

func rotatePeerToken(ctx context.Context, store busTokenRotator, req peerTokenRequest) (string, error) {
	token := busTokenPrefix + randomHex(24)
	ok, err := store.RotateBusIdentity(ctx, db.BusIdentity{
		ID: req.ID, Role: req.Role, Name: clip(strings.TrimSpace(req.Name), 80),
	}, hashToken(token))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: %s", httpauth.ErrPeerRoleConflict, req.ID)
	}
	return token, nil
}

func (h *Hub) peerTokenRoutes(open *http.ServeMux) {
	httpauth.RegisterPeerTokenRoutes(open, h.peerTokenDeps())
}

func (h *Hub) peerTokenDeps() httpauth.PeerTokenDeps {
	return httpauth.PeerTokenDeps{
		Authorize: func(r *http.Request) bool {
			token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			return h.sourceOf(r) == sourceLoopback && remoteIP(r).IsLoopback() &&
				bearer && token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(h.cfg.Token)) == 1
		},
		Validate: func(req httpauth.PeerTokenRequest) error {
			return validatePeerTokenRequest(req, h.cfg)
		},
		Rotate: func(ctx context.Context, req httpauth.PeerTokenRequest) (string, error) {
			store, ok := h.busStore().(busTokenRotator)
			if !ok {
				return "", httpauth.ErrPeerTokenStoreUnavailable
			}
			return rotatePeerToken(ctx, store, req)
		},
		Rotated: func(id string) {
			h.ownersChanged()
			h.busHangUp(id, bus.CloseRevoked, "its token was replaced")
		},
	}
}
