package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type WorktreeCreateParams = devicewire.WorktreeCreateParams

type checkoutReceipt struct {
	Request, Source, Common, Destination, InitialHead string
	Reserved, Checkout, GitDir                        string
	Result                                            proto.WorktreeCreateResult
	FilesReady, NeedsTerminal, OpeningTerminal        bool
}

// CreateWorktreeOnce serializes explicit Agent checkouts across processes. Only
// a matching node journal can authorize reuse of a nonempty destination.
func (n *Service) CreateWorktreeOnce(ctx context.Context, in WorktreeCreateParams, reserve bool, create func() (proto.WorktreeCreateResult, error)) (proto.WorktreeCreateResult, error) {
	return n.createWorktreeOnce(ctx, in, reserve, create, nil)
}

type checkoutStep func() (proto.WorktreeCreateResult, error)

// Before creation, serialize even aliases which differ by more than case.
// This key can over-serialize distinct paths but never grants ownership.
func checkoutAlias(path string) string {
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(path)))
}

// Recover the physical directory spelling, including parent aliases. APFS
// allows aliases beyond EqualFold (e.g. composed and decomposed accents).
// Only a filesystem identity match can change an existing component.
func checkoutDestination(path string) string {
	return managedworkspace.CheckoutSpelling(realPath(filepath.Clean(path)))
}

func (n *Service) createWorktreeOnce(ctx context.Context, in WorktreeCreateParams, reserve bool, create, open checkoutStep) (proto.WorktreeCreateResult, error) {
	path := proto.ExpandHome(strings.TrimSpace(in.Path), n.home)
	if in.WorkspaceKey == "" && (!filepath.IsAbs(path) || n.dir == "") {
		return create() // ordinary validation, no fixed destination or receipt store
	}
	var empty proto.WorktreeCreateResult
	if err := in.ValidateWorkspaceKey(); err != nil {
		return empty, err
	}
	root, err := n.ControlDir("task-workspaces")
	if err != nil {
		return empty, err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return empty, err
	}
	key := filepath.Join(root, "checkout-"+taskworkspace.Hash(in.WorkspaceKey))
	dest := checkoutDestination(path)
	// Before the leaf exists its on-disk spelling is unknowable. Serialize
	// aliases during creation, then resolve the winner's actual directory.
	// Two distinct case-sensitive paths share no owner record.
	aliases := filepath.Join(root, "checkout-alias-"+taskworkspace.Hash(checkoutAlias(dest)))
	locks := []string{key, aliases, filepath.Join(root, "root-"+taskworkspace.Hash(dest))}
	if in.WorkspaceKey == "" {
		locks = locks[1:]
	}
	for i, name := range locks {
		if i == len(locks)-1 {
			dest = checkoutDestination(path)
			name = filepath.Join(root, "root-"+taskworkspace.Hash(dest))
		}
		if err := managedworkspace.NoLinks(name + ".lock"); err != nil {
			return empty, err
		}
		release, err := link.LockFile(name+".lock", true)
		if err != nil {
			return empty, err
		}
		defer release()
	}
	// Requests A and B can share an empty destination (and even its inode).
	// Ownership must therefore be checked under the destination lock as
	// well as the request lock, before accepting either kind of receipt.
	ownerFile := filepath.Join(root, "checkout-owner-"+taskworkspace.Hash(dest)+".json")
	if err := managedworkspace.NoLinks(ownerFile); err != nil {
		return empty, err
	}
	if in.WorkspaceKey == "" {
		// An old hub or a manual checkout can fill a directory reserved by
		// a crashed operation. Revoke that intent before the unkeyed host
		// writes, without displacing a checkout which already occupies it.
		if _, err := os.Stat(ownerFile); err == nil {
			entries, err := os.ReadDir(dest)
			if !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
				return empty, pathTakenError(ctx, in.Path)
			}
			if err := WriteReceipt(ownerFile, ""); err != nil {
				return empty, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return empty, err
		}
		return create()
	}
	file := key + ".json"
	if err := managedworkspace.NoLinks(file); err != nil {
		return empty, err
	}
	source, err := RepoAt(ctx, proto.ExpandHome(in.Cwd, n.home))
	if err != nil {
		return empty, err
	}
	common, err := managedworkspace.ReadGit(ctx, source.root, "rev-parse", "--git-common-dir")
	if err != nil {
		return empty, err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(source.root, common)
	}
	common = realPath(common)
	origin, err := FileID(common)
	if err != nil {
		return empty, err
	}
	var receipt checkoutReceipt
	raw, err := os.ReadFile(file)
	switch {
	case err == nil:
		if json.Unmarshal(raw, &receipt) != nil || receipt.Request != taskworkspace.Hash(in) || receipt.Source != source.root || receipt.Common != origin || receipt.Destination != dest {
			return empty, pathTakenError(ctx, in.Path)
		}
		owner, err := os.ReadFile(ownerFile)
		var creator string
		if err != nil || json.Unmarshal(owner, &creator) != nil || creator != receipt.Request {
			return empty, pathTakenError(ctx, in.Path)
		}
		if receipt.Reserved != "" {
			if id, err := FileID(in.Path); err != nil || id != receipt.Reserved {
				return empty, pathTakenError(ctx, in.Path)
			}
		}
		if receipt.Result.Path != "" || managedworkspace.CheckFixedRegistration(ctx, dest, common) == "" {
			return receipt.confirm(ctx, file, in, common, open)
		}
		if _, err := n.CheckoutPath(ctx, source.root, in.Path); err != nil {
			return empty, err
		}
	case errors.Is(err, os.ErrNotExist):
		// A failed first check must never leave an intent that can adopt
		// someone else's existing checkout on the next request.
		if _, err := n.CheckoutPath(ctx, source.root, in.Path); err != nil {
			return empty, err
		}
		if err := CheckBranch(ctx, source.root, in.Branch); err != nil {
			return empty, err
		}
		head, err := managedworkspace.RefTip(ctx, common, "refs/heads/"+in.Branch)
		if err != nil {
			return empty, err
		}
		if head == "" {
			head, err = managedworkspace.ReadGit(ctx, source.root, "rev-parse", "HEAD")
			if err != nil {
				return empty, err
			}
		}
		receipt = checkoutReceipt{Request: taskworkspace.Hash(in), Source: source.root, Common: origin, Destination: dest, InitialHead: head}
		// Git accepts an empty directory, so pin its identity before add.
		// Native engines can require a missing path. Never pre-create for them.
		if reserve {
			if err := os.MkdirAll(in.Path, 0700); err != nil {
				return empty, err
			}
			receipt.Reserved, err = FileID(in.Path)
			if err != nil {
				return empty, err
			}
		}
		receipt.NeedsTerminal = open != nil
		if err := WriteReceipt(ownerFile, receipt.Request); err != nil {
			return empty, err
		}
		if err := WriteReceipt(file, receipt); err != nil {
			return empty, err
		}
	default:
		return empty, err
	}
	result, err := create()
	if err != nil {
		return empty, err
	}
	if result.Path == "" || checkoutDestination(result.Path) != dest || result.Branch != in.Branch {
		return empty, pathTakenError(ctx, in.Path)
	}
	receipt.Result = result
	return receipt.confirm(ctx, file, in, common, open)
}

// An interruption inside the host may leave only the intent. In that case
// require the exact linked registration, checkout branch and frozen commit.
// A completed receipt additionally pins both directories by filesystem ID.
func (r *checkoutReceipt) confirm(ctx context.Context, file string, in WorktreeCreateParams, common string, open checkoutStep) (proto.WorktreeCreateResult, error) {
	var empty proto.WorktreeCreateResult
	dest := r.Destination
	checkout, err := FileID(in.Path)
	if err != nil || r.Reserved != "" && r.Reserved != checkout || managedworkspace.CheckFixedRegistration(ctx, dest, common) != "" {
		return empty, pathTakenError(ctx, in.Path)
	}
	branch, err := managedworkspace.ReadGit(ctx, dest, "symbolic-ref", "HEAD")
	if err != nil || branch != "refs/heads/"+in.Branch {
		return empty, pathTakenError(ctx, in.Path)
	}
	dir, err := managedworkspace.ReadGit(ctx, dest, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return empty, err
	}
	admin, err := FileID(dir)
	if err != nil {
		return empty, err
	}
	if r.Checkout != "" && (checkout != r.Checkout || admin != r.GitDir || r.Result.Branch != in.Branch || checkoutDestination(r.Result.Path) != dest) {
		return empty, pathTakenError(ctx, in.Path)
	}
	if !r.FilesReady {
		// Git links the checkout before CoW populates its files. Neither that
		// registration nor a populated index proves checkout completion.
		head, err := managedworkspace.ReadGit(ctx, dest, "rev-parse", "HEAD")
		if err != nil || head != r.InitialHead {
			return empty, pathTakenError(ctx, in.Path)
		}
		if !checkoutPopulated(ctx, dest, dir) {
			return empty, workspacePending(errors.New("worktree files are not ready"))
		}
		if r.Result.Path == "" {
			r.Result = proto.WorktreeCreateResult{Path: in.Path, Branch: in.Branch}
		}
		r.Checkout, r.GitDir, r.FilesReady = checkout, admin, true
		if err := WriteReceipt(file, r); err != nil {
			return empty, workspacePending(err)
		}
	}
	if !r.NeedsTerminal {
		return r.Result, nil
	}
	if open == nil || r.OpeningTerminal {
		return empty, workspacePending(errors.New("worktree terminal awaits confirmation"))
	}
	// A definite failure can retry the terminal alone. A lost reply must
	// not start a second terminal on the next node process.
	r.OpeningTerminal = true
	if err := WriteReceipt(file, r); err != nil {
		return empty, workspacePending(err)
	}
	result, err := open()
	if err != nil {
		// Transport and decoding errors after terminal.run have unknown
		// delivery, even when they look like ordinary I/O failures.
		if errors.Is(err, host.ErrNotDelivered) || errors.Is(err, rpc.ErrNotSent) {
			r.OpeningTerminal = false
			if saveErr := WriteReceipt(file, r); saveErr != nil {
				return empty, workspacePending(saveErr)
			}
		}
		return empty, workspacePending(err)
	}
	if result.WorkspaceID == "" || result.Branch != in.Branch || checkoutDestination(result.Path) != dest {
		return empty, workspacePending(errors.New("worktree terminal identity mismatch"))
	}
	r.Result, r.NeedsTerminal, r.OpeningTerminal = result, false, false
	if err := WriteReceipt(file, r); err != nil {
		return empty, workspacePending(err)
	}
	return result, nil
}

func checkoutPopulated(ctx context.Context, path, admin string) bool {
	index, err := os.Lstat(filepath.Join(admin, "index"))
	if err != nil || !index.Mode().IsRegular() || index.Size() == 0 {
		return false
	}
	if _, err := managedworkspace.ReadGit(ctx, path, "diff", "--cached", "--quiet", "--no-ext-diff", "HEAD", "--"); err != nil {
		return false
	}
	_, err = managedworkspace.ReadGit(ctx, path, "diff", "--quiet", "--no-ext-diff", "--")
	return err == nil
}

func workspacePending(err error) error {
	return &rpc.Error{Code: "worktree_receipt_pending", Message: err.Error(), Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
