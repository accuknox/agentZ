package filesystem

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/bluekeyes/go-gitdiff/gitdiff"
	"k8s.io/utils/ptr"
)

// GitRequest is the gateway-to-filesystem protocol. It never carries credentials.
type GitRequest struct {
	Root       string                      `json:"root"`
	Directory  string                      `json:"directory"`
	Branch     string                      `json:"branch"`
	BaseBranch string                      `json:"base_branch"`
	Prepare    bool                        `json:"prepare"`
	Git        gatewayapi.CodingGitRequest `json:"git"`
}

var diffArgs = []string{"--no-ext-diff", "--no-textconv", "--no-color", "--full-index", "--src-prefix=a/", "--dst-prefix=b/"}

// git handles only local repository operations. Authenticated transport belongs
// to the trusted gateway. Only Git objects cross this boundary.
func (s *service) git(w http.ResponseWriter, r *http.Request) {
	var req GitRequest
	r.Body = http.MaxBytesReader(w, r.Body, 90<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeFailure(w, r, badRequest("invalid Git request", err))
		return
	}
	// Reads do not wait behind repository mutations or unrelated file writes.
	readOnly := slices.Contains([]gatewayapi.CodingGitRequestOperation{
		gatewayapi.CodingGitDiscover, gatewayapi.CodingGitStatus, gatewayapi.CodingGitDiff, gatewayapi.CodingGitStashes,
	}, req.Git.Operation)
	if req.Prepare || !readOnly {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if r.Method == http.MethodDelete {
		s.deleteProject(w, r, req.Root)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	result, err := s.runGit(ctx, req)
	if err != nil {
		writeFailure(w, r, &failure{
			status:  http.StatusConflict,
			code:    "git_conflict",
			message: err.Error(),
			cause:   err,
		})
		return
	}
	writeJSON(w, r, http.StatusOK, result)
}

// deleteProject removes the whole root, including incomplete clones and Git
// metadata, without requiring a working repository or following links inside
// it. The gateway derives this root from the project owner and ID.
func (s *service) deleteProject(w http.ResponseWriter, r *http.Request, root string) {
	parts := strings.Split(root, "/")
	projectRoot := len(parts) == 4 && parts[0] == "Projects" && parts[2] == "github"
	localRoot := filepath.IsLocal(root) && filepath.Clean(root) == root
	if !projectRoot || !localRoot {
		writeFailure(w, r, badRequest("invalid project root", nil))
		return
	}
	for i := 1; i < len(parts); i++ {
		info, err := s.root.Lstat(strings.Join(parts[:i], "/"))
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			writeFailure(w, r, badRequest("project parent must be a directory", err))
			return
		}
	}
	if err := s.root.RemoveAll(root); err != nil {
		writeFailure(w, r, internalFailure("delete project files", err))
		return
	}
	writeJSON(w, r, http.StatusOK, gatewayapi.CodingGitResult{})
}

var gitMutations = map[gatewayapi.CodingGitRequestOperation]func(*gitSession) error{
	gatewayapi.CodingGitStashCreate:   (*gitSession).stashCreate,
	gatewayapi.CodingGitStashApply:    (*gitSession).stashApply,
	gatewayapi.CodingGitStashPop:      (*gitSession).stashApply,
	gatewayapi.CodingGitStashDrop:     (*gitSession).stashApply,
	gatewayapi.CodingGitPrepareCommit: (*gitSession).prepareCommit,
	gatewayapi.CodingGitStage:         (*gitSession).stage,
	gatewayapi.CodingGitUnstage:       (*gitSession).stage,
	gatewayapi.CodingGitImport:        (*gitSession).importCommits,
	gatewayapi.CodingGitApplyCommit:   (*gitSession).importCommits,
	gatewayapi.CodingGitRename:        (*gitSession).rename,
	gatewayapi.CodingGitCreateBranch:  (*gitSession).createBranch,
	gatewayapi.CodingGitCheckout:      (*gitSession).checkout,
}

// gitSession runs one local Git operation inside a managed project checkout.
type gitSession struct {
	ctx        context.Context
	files      *os.Root
	req        GitRequest
	op         gatewayapi.CodingGitRequestOperation
	root       string
	repo       string
	directory  string
	paths      []string
	comparison gatewayapi.CodingGitComparison
	result     gatewayapi.CodingGitResult
}

func (s *service) runGit(ctx context.Context, req GitRequest) (gatewayapi.CodingGitResult, error) {
	g := &gitSession{
		ctx:        ctx,
		files:      s.root,
		req:        req,
		op:         req.Git.Operation,
		paths:      ptr.Deref(req.Git.Paths, []string{}),
		comparison: ptr.Deref(req.Git.Comparison, gatewayapi.CodingGitUnstaged),
		result:     gatewayapi.CodingGitResult{Files: []gatewayapi.CodingGitFile{}},
	}
	for _, name := range []string{req.Root, req.Directory} {
		managed := filepath.IsLocal(name) && filepath.Clean(name) == name && strings.HasPrefix(name, "Projects/")
		if !managed {
			return g.result, errors.New("git directory must be a managed project path")
		}
	}
	if !strings.HasPrefix(req.Directory, req.Root+"/") {
		return g.result, errors.New("worktree does not belong to project")
	}
	if g.op == gatewayapi.CodingGitRemove {
		if _, err := s.root.Lstat(req.Directory); errors.Is(err, os.ErrNotExist) {
			return g.result, nil
		}
	}
	// A delayed status read must not recreate a project after cleanup.
	if req.Prepare {
		if err := s.root.MkdirAll(req.Root, 0o700); err != nil {
			return g.result, err
		}
	}
	root, err := filepath.EvalSymlinks(filepath.Join(s.root.Name(), req.Root))
	if err != nil {
		return g.result, err
	}
	home, err := filepath.EvalSymlinks(s.root.Name())
	if err != nil {
		return g.result, err
	}
	if rel, err := filepath.Rel(home, root); err != nil || !filepath.IsLocal(rel) {
		return g.result, errors.New("project escapes agent home")
	}
	g.root = root
	g.repo = filepath.Join(root, "repo")
	g.directory = filepath.Join(home, req.Directory)
	if g.op == gatewayapi.CodingGitDiscover {
		err := g.discover()
		return g.result, err
	}
	if req.Prepare {
		if err := g.prepare(); err != nil {
			return g.result, err
		}
	}
	if err := g.openCheckout(); err != nil {
		return g.result, err
	}
	if err := g.readStatus(); err != nil {
		return g.result, err
	}
	if req.Git.ExpectedHead != nil && *req.Git.ExpectedHead != g.result.Head {
		return g.result, errors.New("checkout changed. Refresh before retrying")
	}
	switch g.op {
	case gatewayapi.CodingGitStashes:
		stashes, err := g.readStashes()
		g.result.Stashes = &stashes
		return g.result, err
	case gatewayapi.CodingGitDiff:
		patches, err := g.readPatches()
		g.result.Patches = &patches
		return g.result, err
	case gatewayapi.CodingGitRemove:
		err := g.remove()
		return g.result, err
	case gatewayapi.CodingGitStatus, gatewayapi.CodingGitExport:
	default:
		mutate, ok := gitMutations[g.op]
		if !ok {
			return g.result, errors.New("unsupported local Git operation")
		}
		if err := mutate(g); err != nil {
			return g.result, err
		}
		if err := g.readStatus(); err != nil {
			return g.result, err
		}
	}
	if err := g.readTracking(); err != nil {
		return g.result, err
	}
	if g.op == gatewayapi.CodingGitExport {
		if err := g.export(); err != nil {
			return g.result, err
		}
	}
	return g.result, nil
}

func (g *gitSession) run(cwd, index string, args ...string) (string, error) {
	command := exec.CommandContext(g.ctx, "git", append([]string{
		"--no-pager", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "credential.helper=", "-c", "protocol.allow=never", "-c", "protocol.file.allow=always",
		"-c", "submodule.recurse=false", "-c", "diff.external=", "-c", "core.attributesFile=/dev/null",
		// Match Unicode paths in patch headers to porcelain status paths.
		"-c", "core.quotePath=false",
	}, args...)...)
	command.Dir = cwd
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0",
		"GIT_AUTHOR_NAME=AgentZ", "GIT_AUTHOR_EMAIL=stash@invalid",
		"GIT_COMMITTER_NAME=AgentZ", "GIT_COMMITTER_EMAIL=stash@invalid",
	}
	if index != "" {
		command.Env = append(command.Env, "GIT_INDEX_FILE="+index)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := command.Start(); err != nil {
		return "", err
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, (64<<20)+1))
	if readErr != nil || len(out) > 64<<20 {
		command.Process.Kill()
	}
	err = command.Wait()
	if readErr != nil {
		return "", readErr
	}
	if len(out) > 64<<20 {
		return "", errors.New("git result exceeds 64 MiB")
	}
	if err != nil {
		if !slices.Contains(args, "--no-index") || exitCode(err) != 1 {
			detail := strings.TrimSpace(stderr.String())
			if detail == "" {
				detail = strings.TrimSpace(string(out))
			}
			return "", fmt.Errorf("git %s: %s: %w", args[0], detail[:min(len(detail), 4000)], err)
		}
	}
	return string(out), nil
}

func writeTemp(pattern string, data []byte) (string, error) {
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	if err := cmp.Or(err, file.Close()); err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func exitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	return -1
}

// git runs in the checkout with the real index.
func (g *gitSession) git(args ...string) (string, error) {
	return g.run(g.directory, "", args...)
}

func (g *gitSession) line(cwd string, args ...string) (string, error) {
	out, err := g.run(cwd, "", args...)
	return strings.TrimSpace(out), err
}

func (g *gitSession) commonDir(cwd string) (string, error) {
	common, err := g.line(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(common)
}

func (g *gitSession) validBranch(cwd, name string) bool {
	_, err := g.run(cwd, "", "check-ref-format", "--branch", name)
	return err == nil
}

func (g *gitSession) branchRef() (string, error) {
	if g.req.Git.Ref == nil {
		return "", errors.New("branch is required")
	}
	if !g.validBranch(g.directory, *g.req.Git.Ref) {
		return "", errors.New("invalid branch")
	}
	return *g.req.Git.Ref, nil
}

func (g *gitSession) discover() error {
	snapshot := gatewayapi.CodingRepositorySnapshot{
		Refs:      []gatewayapi.CodingRef{},
		Worktrees: []gatewayapi.CodingDiscoveredWorktree{},
	}
	common, err := g.commonDir(g.repo)
	if err != nil {
		return err
	}
	raw, err := g.run(g.repo, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for record := range strings.SplitSeq(raw, "\x00\x00") {
		if record == "" {
			continue
		}
		tree := gatewayapi.CodingDiscoveredWorktree{Available: true}
		var directory string
		for field := range strings.SplitSeq(record, "\x00") {
			key, value, _ := strings.Cut(field, " ")
			switch key {
			case "worktree":
				directory = value
			case "branch":
				tree.Branch = strings.TrimPrefix(value, "refs/heads/")
			case "HEAD":
				tree.Head = value
			case "locked":
				tree.Locked = true
			case "prunable", "bare":
				tree.Available = false
				tree.Reason = new("Checkout is unavailable")
			}
		}
		rel, err := filepath.Rel(g.root, directory)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		tree.Directory = "/home/agentz/" + filepath.ToSlash(filepath.Join(g.req.Root, rel))
		resolved, resolveErr := filepath.EvalSymlinks(directory)
		resolvedRel, relErr := filepath.Rel(g.root, resolved)
		switch {
		case resolveErr != nil:
			tree.Available = false
			tree.Reason = new("Checkout directory is missing")
		case relErr != nil || !filepath.IsLocal(resolvedRel):
			tree.Available = false
			tree.Reason = new("Checkout leaves the project directory")
		case tree.Available:
			if actual, err := g.commonDir(resolved); err != nil || actual != common {
				tree.Available = false
				tree.Reason = new("Checkout belongs to another repository")
			}
		}
		snapshot.Worktrees = append(snapshot.Worktrees, tree)
	}
	raw, err = g.run(g.repo, "", "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(committerdate:unix)%00%(symref)", "refs/heads/", "refs/remotes/")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(raw, "\n"), "\n") {
		fields := strings.Split(line, "\x00")
		if len(fields) != 4 || fields[3] != "" {
			continue
		}
		ref := gatewayapi.CodingRef{Ref: fields[0], Head: fields[1]}
		ref.Remote = strings.HasPrefix(ref.Ref, "refs/remotes/")
		ref.Name = strings.TrimPrefix(strings.TrimPrefix(ref.Ref, "refs/heads/"), "refs/remotes/")
		ref.CommittedAt, err = strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return err
		}
		ref.Default = ref.Name == g.req.BaseBranch || ref.Name == "origin/"+g.req.BaseBranch
		for _, tree := range snapshot.Worktrees {
			if !ref.Remote && tree.Branch == ref.Name && tree.Available {
				ref.Worktree = &tree.Directory
				ref.Current = tree.Directory == "/home/agentz/"+g.req.Directory
				break
			}
		}
		snapshot.Refs = append(snapshot.Refs, ref)
	}
	snapshot.TotalCount = len(snapshot.Refs)
	g.result.Repository = &snapshot
	return nil
}

func (g *gitSession) importBundle() error {
	if g.req.Git.Bundle == nil || len(*g.req.Git.Bundle) == 0 {
		return errors.New("repository bundle is required")
	}
	bundle, err := writeTemp("agentz-import-*.bundle", *g.req.Git.Bundle)
	if err != nil {
		return err
	}
	defer os.Remove(bundle)
	if _, err := g.run(g.repo, "", "bundle", "verify", bundle); err != nil {
		return err
	}
	namespace := "refs/remotes/origin/"
	if g.op == gatewayapi.CodingGitApplyCommit {
		namespace = "refs/agentz/incoming/"
	}
	_, err = g.run(g.repo, "", "fetch", "--prune", "--no-tags", "--no-recurse-submodules", bundle, "+refs/heads/*:"+namespace+"*")
	return err
}

func (g *gitSession) prepare() error {
	repo, branch := g.repo, g.req.BaseBranch
	if !g.validBranch(g.root, branch) {
		return errors.New("invalid base branch")
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, err := g.run(g.root, "", "init", "--initial-branch="+branch, repo); err != nil {
			return err
		}
	}
	_, headErr := g.run(repo, "", "rev-parse", "HEAD")
	if headErr != nil {
		if err := g.importBundle(); err != nil {
			return err
		}
	}
	base := "refs/remotes/origin/" + branch
	if g.req.Git.Ref != nil {
		base = *g.req.Git.Ref
		if !strings.HasPrefix(base, "refs/heads/") && !strings.HasPrefix(base, "refs/remotes/") {
			return errors.New("invalid base ref")
		}
	}
	files, err := g.run(repo, "", "ls-tree", "-r", "-z", base)
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(files, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			return errors.New("submodules are not supported yet")
		}
		_, name, ok := strings.Cut(entry, "\t")
		if !ok || filepath.Base(name) != ".gitattributes" {
			continue
		}
		attributes, err := g.run(repo, "", "show", base+":"+name)
		if err != nil {
			return err
		}
		if slices.Contains(strings.Fields(attributes), "filter=lfs") {
			return errors.New("git LFS repositories are not supported yet")
		}
	}
	if headErr != nil {
		_, err := g.run(repo, "", "checkout", "-B", branch, "refs/remotes/origin/"+branch)
		if err != nil {
			return err
		}
	}
	if g.directory == repo {
		return nil
	}
	if _, err := os.Stat(g.directory); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !g.validBranch(repo, g.req.Branch) {
		return errors.New("invalid worktree branch")
	}
	_, err = g.run(repo, "", "worktree", "add", "-b", g.req.Branch, g.directory, base)
	return err
}

func (g *gitSession) openCheckout() error {
	resolved, err := filepath.EvalSymlinks(g.directory)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(g.root, resolved); err != nil || !filepath.IsLocal(rel) {
		return errors.New("worktree escapes project")
	}
	g.directory = resolved
	common, err := g.commonDir(g.directory)
	if err != nil {
		return err
	}
	expected, err := filepath.EvalSymlinks(filepath.Join(g.repo, ".git"))
	if err != nil || common != expected {
		return errors.New("checkout belongs to another repository")
	}
	for _, name := range g.paths {
		if !filepath.IsLocal(name) || name == ".git" || strings.HasPrefix(name, ".git/") {
			return errors.New("invalid file path")
		}
	}
	if g.req.Git.Stash != nil {
		oid, err := hex.DecodeString(*g.req.Git.Stash)
		if err != nil || (len(oid) != 20 && len(oid) != 32) {
			return errors.New("invalid stash object")
		}
	}
	return nil
}

func (g *gitSession) readStashes() ([]gatewayapi.CodingGitStash, error) {
	output, err := g.git("stash", "list", "--format=%gd%x00%H%x00%cI%x00%gs%x00")
	if err != nil {
		return nil, err
	}
	entries := strings.Split(output, "\x00")
	stashes := make([]gatewayapi.CodingGitStash, 0, len(entries)/4)
	for i := 0; i+3 < len(entries); i += 4 {
		created, err := time.Parse(time.RFC3339, entries[i+2])
		if err != nil {
			return nil, fmt.Errorf("read stash date: %w", err)
		}
		stashes = append(stashes, gatewayapi.CodingGitStash{
			Reference: strings.TrimSpace(entries[i]),
			Oid:       entries[i+1],
			CreatedAt: created,
			Message:   entries[i+3],
		})
	}
	return stashes, nil
}

func (g *gitSession) readStatus() error {
	var err error
	if g.result.Head, err = g.line(g.directory, "rev-parse", "--verify", "HEAD"); err != nil {
		if _, err := g.git("symbolic-ref", "HEAD"); err != nil {
			return err
		}
	}
	if g.result.Branch, err = g.line(g.directory, "branch", "--show-current"); err != nil {
		return err
	}
	status, err := g.git("status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return err
	}
	g.result.Files = []gatewayapi.CodingGitFile{}
	g.result.Tree = nil
	entries := strings.Split(strings.TrimSuffix(status, "\x00"), "\x00")
	digest := sha256.New()
	fmt.Fprint(digest, g.result.Head, "\x00", status)
	conflicts := false
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if entry == "" {
			continue
		}
		if len(entry) < 4 {
			return errors.New("invalid Git status response")
		}
		file := gatewayapi.CodingGitFile{
			Path:     entry[3:],
			Index:    entry[:1],
			Worktree: entry[1:2],
			Conflict: strings.Contains(entry[:2], "U") || entry[:2] == "AA" || entry[:2] == "DD",
		}
		conflicts = conflicts || file.Conflict
		if file.Index == "R" || file.Index == "C" || file.Worktree == "R" || file.Worktree == "C" {
			i++
			if i >= len(entries) {
				return errors.New("invalid Git rename response")
			}
			file.PreviousPath = new(entries[i])
		}
		info, err := os.Lstat(filepath.Join(g.directory, file.Path))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if info != nil {
			fmt.Fprintf(digest, "%s\x00%d:%d:%d\x00", file.Path, info.Size(), info.ModTime().UnixNano(), info.Mode())
		}
		g.result.Files = append(g.result.Files, file)
	}
	if !conflicts {
		tree, err := g.line(g.directory, "write-tree")
		if err != nil {
			return err
		}
		g.result.Tree = &tree
		fmt.Fprint(digest, tree)
	}
	g.result.Revision = fmt.Sprintf("%x", digest.Sum(nil))
	return nil
}

// readPatches leaves patch bodies to Git. Reads parse only file headers. Full
// hunk parsing is reserved for mutations so reviewing large files does not
// build a second AST.
func (g *gitSession) readPatches() ([]gatewayapi.CodingGitPatch, error) {
	stash := g.req.Git.Stash
	args := slices.Concat([]string{"--literal-pathspecs", "diff"}, diffArgs, []string{"--unified=3", "--diff-filter=ACDMRT"})
	switch {
	case stash != nil:
		args = append(args, *stash+"^1", *stash)
	case g.comparison == gatewayapi.CodingGitStaged:
		args = append(args, "--cached")
	case g.comparison == gatewayapi.CodingGitAll:
		base := g.result.Head
		if base == "" {
			empty, err := g.line(g.directory, "hash-object", "-t", "tree", "/dev/null")
			if err != nil {
				return nil, err
			}
			base = empty
		}
		args = append(args, base)
	}
	patch, err := g.git(append(append(args, "--"), g.paths...)...)
	if err != nil {
		return nil, err
	}
	chunks := []string{patch}
	switch {
	case stash != nil:
		if _, err := g.git("rev-parse", "--verify", *stash+"^3"); err != nil {
			break
		}
		args := []string{
			"--literal-pathspecs", "diff-tree", "--root", "--no-commit-id", "-r", "-p",
			"--no-ext-diff", "--no-textconv", "--no-color", "--full-index", *stash + "^3", "--",
		}
		patch, err := g.git(append(args, g.paths...)...)
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, patch)
	case g.comparison != gatewayapi.CodingGitStaged:
		patch, err := g.untrackedPatch()
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, patch)
	}
	return splitPatches(chunks, len(g.result.Files))
}

func (g *gitSession) untrackedPatch() (string, error) {
	var untracked []string
	for _, file := range g.result.Files {
		if file.Index == "?" && (g.req.Git.Paths == nil || slices.Contains(g.paths, file.Path)) {
			untracked = append(untracked, file.Path)
		}
	}
	switch len(untracked) {
	case 0:
		return "", nil
	case 1:
		return g.git(slices.Concat([]string{"diff", "--no-index"}, diffArgs, []string{"--", "/dev/null", untracked[0]})...)
	}
	// Batch intent-to-add entries in an isolated index. The real index is
	// never changed, and Git still owns binary, symlink and path handling.
	tmp, err := os.MkdirTemp("", "agentz-review-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	spec := filepath.Join(tmp, "paths")
	paths := strings.Join(untracked, "\x00") + "\x00"
	if err := os.WriteFile(spec, []byte(paths), 0o600); err != nil {
		return "", err
	}
	_, err = g.run(g.directory, index, "--literal-pathspecs", "add", "--intent-to-add",
		"--pathspec-from-file="+spec, "--pathspec-file-nul")
	if err != nil {
		return "", err
	}
	return g.run(g.directory, index, append([]string{"diff"}, diffArgs...)...)
}

func splitPatches(chunks []string, capacity int) ([]gatewayapi.CodingGitPatch, error) {
	patches := make([]gatewayapi.CodingGitPatch, 0, capacity)
	// Reuse the parser's input buffer instead of allocating 4 KiB per file.
	headers := bufio.NewReader(strings.NewReader(""))
	size := 0
	for _, chunk := range chunks {
		size += len(chunk)
		if size > 64<<20 {
			return nil, errors.New("comparison exceeds 64 MiB")
		}
		for chunk != "" {
			// Git frames each file with an unprefixed diff header. Hunk contents
			// always carry a space, + or - prefix, including header-looking text.
			end := len(chunk)
			if next := strings.Index(chunk, "\ndiff --git "); next >= 0 {
				end = next + 1
			}
			patch := chunk[:end]
			chunk = chunk[end:]
			header, _, text := strings.Cut(patch, "\n@@ ")
			headers.Reset(strings.NewReader(header))
			files, _, err := gitdiff.Parse(headers)
			if err != nil {
				return nil, err
			}
			if len(files) != 1 {
				return nil, errors.New("invalid Git file header")
			}
			file := files[0]
			name := file.NewName
			if file.IsDelete {
				name = file.OldName
			}
			plain := !file.IsBinary && !file.IsRename && !file.IsCopy && !file.IsDelete && file.NewMode == 0
			patches = append(patches, gatewayapi.CodingGitPatch{
				Path:          name,
				Patch:         patch,
				Revision:      fmt.Sprintf("%x", sha256.Sum256([]byte(patch))),
				Binary:        file.IsBinary,
				CanStageHunks: plain && text,
			})
		}
	}
	return patches, nil
}

func (g *gitSession) stashCreate() error {
	if g.req.Git.Revision == nil || *g.req.Git.Revision != g.result.Revision {
		return errors.New("checkout changed. Review before stashing")
	}
	if g.result.Tree == nil {
		return errors.New("resolve conflicts before stashing")
	}
	args := []string{"stash", "push", "--quiet"}
	switch g.comparison {
	case gatewayapi.CodingGitAll:
		args = append(args, "--include-untracked")
	case gatewayapi.CodingGitStaged:
		args = append(args, "--staged")
	}
	if g.req.Git.Message != nil {
		args = append(args, "--message", *g.req.Git.Message)
	}
	_, err := g.git(args...)
	return err
}

func (g *gitSession) stashApply() error {
	if g.req.Git.Stash == nil {
		return errors.New("select a stash")
	}
	stashes, err := g.readStashes()
	if err != nil {
		return err
	}
	index := slices.IndexFunc(stashes, func(stash gatewayapi.CodingGitStash) bool {
		return stash.Oid == *g.req.Git.Stash
	})
	if index < 0 {
		return errors.New("stash changed. Refresh before retrying")
	}
	selected := stashes[index]
	if g.op != gatewayapi.CodingGitStashDrop {
		args := []string{"stash", "apply"}
		if ptr.Deref(g.req.Git.RestoreIndex, false) {
			args = append(args, "--index")
		}
		// Apply by immutable object identity. A conflict leaves the stash intact.
		if _, err := g.git(append(args, selected.Oid)...); err != nil {
			return err
		}
	}
	if g.op == gatewayapi.CodingGitStashApply {
		return nil
	}
	current, err := g.readStashes()
	if err != nil {
		return err
	}
	if !slices.Equal(stashes, current) {
		return errors.New("stash list changed. The saved entry was kept, so refresh before removing it")
	}
	_, err = g.git("stash", "drop", selected.Reference)
	return err
}

func (g *gitSession) prepareCommit() error {
	if g.req.Git.Revision == nil || *g.req.Git.Revision != g.result.Revision {
		return errors.New("checkout changed. Refresh before committing")
	}
	if g.result.Head == "" || g.result.Tree == nil {
		return errors.New("resolve conflicts and create an initial commit first")
	}
	// An explicit selection replaces staging so excluded files stay out.
	if g.req.Git.Paths != nil {
		if len(g.paths) == 0 {
			return errors.New("select files first")
		}
		if _, err := g.git("reset", "HEAD", "--"); err != nil {
			return err
		}
	}
	_, err := g.git(append([]string{"--literal-pathspecs", "add", "-A", "--"}, g.paths...)...)
	return err
}

func (g *gitSession) stage() error {
	if len(g.paths) == 0 {
		return errors.New("select files first")
	}
	unstage := g.op == gatewayapi.CodingGitUnstage
	hunk := g.req.Git.Hunk
	if hunk == nil {
		if g.req.Git.Revision != nil && *g.req.Git.Revision != g.result.Revision {
			return errors.New("checkout changed since review. Refresh before staging")
		}
		args := []string{"--literal-pathspecs", "add", "--"}
		switch {
		case unstage && g.result.Head == "":
			args = []string{"--literal-pathspecs", "rm", "--cached", "--"}
		case unstage:
			args = []string{"--literal-pathspecs", "reset", "HEAD", "--"}
		}
		_, err := g.git(append(args, g.paths...)...)
		return err
	}
	if len(g.paths) != 1 || g.req.Git.Revision == nil || *hunk < 0 {
		return errors.New("a reviewed file and hunk are required")
	}
	expected := gatewayapi.CodingGitUnstaged
	if unstage {
		expected = gatewayapi.CodingGitStaged
	}
	if g.comparison != expected {
		return errors.New("select the staged or unstaged comparison first")
	}
	patches, err := g.readPatches()
	if err != nil {
		return err
	}
	if len(patches) != 1 || patches[0].Revision != *g.req.Git.Revision {
		return errors.New("file changed since review. Refresh before staging")
	}
	if !patches[0].CanStageHunks {
		return errors.New("this change must be staged as a whole file")
	}
	files, _, err := gitdiff.Parse(strings.NewReader(patches[0].Patch))
	if err != nil {
		return err
	}
	if len(files) != 1 || *hunk >= len(files[0].TextFragments) {
		return errors.New("invalid Git hunk")
	}
	file := files[0]
	file.TextFragments = []*gitdiff.TextFragment{file.TextFragments[*hunk]}
	patch, err := writeTemp("agentz-hunk-*.patch", []byte(file.String()))
	if err != nil {
		return err
	}
	defer os.Remove(patch)
	args := []string{"apply", "--cached", "--whitespace=nowarn"}
	if unstage {
		args = append(args, "--reverse")
	}
	// Git applies the exact reviewed patch under its index lock. Failure leaves
	// the index unchanged. Never use --reject or stage regenerated contents.
	_, err = g.git(append(args, "--", patch)...)
	return err
}

func (g *gitSession) importCommits() error {
	apply := g.op == gatewayapi.CodingGitApplyCommit
	expectedHead, expectedTree := g.req.Git.ExpectedHead, g.req.Git.ExpectedTree
	if apply {
		if g.req.Git.Ref == nil || expectedHead == nil || expectedTree == nil {
			return errors.New("branch, expected HEAD and tree are required")
		}
		if *expectedHead == "" {
			return errors.New("create an initial commit first")
		}
	}
	if err := g.importBundle(); err != nil {
		return err
	}
	if g.req.Git.Ref == nil {
		return nil
	}
	ref, err := g.branchRef()
	if err != nil {
		return err
	}
	if !apply {
		_, err = g.git("merge", "--ff-only", "refs/remotes/origin/"+ref)
		return err
	}
	if g.result.Branch != ref {
		return errors.New("branch changed. Refresh before committing")
	}
	staged, err := g.line(g.directory, "write-tree")
	if err != nil {
		return err
	}
	if staged != *expectedTree {
		return errors.New("staged changes changed. Review the diff again")
	}
	commit, err := g.line(g.directory, "rev-parse", "--verify", "refs/agentz/incoming/"+ref+"^{commit}")
	if err != nil {
		return err
	}
	commitTree, err := g.line(g.directory, "rev-parse", commit+"^{tree}")
	if err != nil {
		return err
	}
	parent, err := g.line(g.directory, "rev-parse", commit+"^")
	if err != nil {
		return err
	}
	if commitTree != *expectedTree || parent != *expectedHead {
		return errors.New("commit does not match the reviewed changes")
	}
	// External Git processes bypass our mutex. Compare the branch tip
	// under Git's ref lock without touching the index or current HEAD.
	_, err = g.git("update-ref", "--no-deref", "-m", "commit: apply reviewed changes", "refs/heads/"+ref, commit, *expectedHead)
	return err
}

func (g *gitSession) rename() error {
	ref, err := g.branchRef()
	if err != nil {
		return err
	}
	if g.result.Branch != g.req.Branch {
		return errors.New("branch changed. Refresh before naming it")
	}
	if g.req.Branch == ref {
		return nil
	}
	// Resolve local collisions under the mutation lock. Git still rejects
	// a target created by an external process before the rename.
	// --exists distinguishes missing refs from malformed ones.
	for suffix := range 101 {
		branch := ref
		if suffix > 0 {
			branch = ref + "-" + strconv.Itoa(suffix)
		}
		_, err := g.git("show-ref", "--exists", "refs/heads/"+branch)
		if err == nil {
			continue
		}
		if exitCode(err) != 2 {
			return err
		}
		_, err = g.git("branch", "-m", "--", g.req.Branch, branch)
		return err
	}
	return fmt.Errorf("no available branch name for %q", ref)
}

func (g *gitSession) createBranch() error {
	if g.req.Git.Ref == nil || g.req.Git.ExpectedHead == nil {
		return errors.New("branch and expected HEAD are required")
	}
	ref, err := g.branchRef()
	if err != nil {
		return err
	}
	_, err = g.git("switch", "-c", ref)
	return err
}

func (g *gitSession) checkout() error {
	ref, err := g.branchRef()
	if err != nil {
		return err
	}
	if len(g.result.Files) > 0 {
		return errors.New("commit or discard changes before switching branches")
	}
	_, err = g.git("checkout", ref)
	return err
}

func (g *gitSession) remove() error {
	if len(g.result.Files) > 0 {
		return errors.New("worktree has uncommitted changes")
	}
	mainCheckout := g.directory == g.repo
	args := []string{"rev-list", "HEAD"}
	if g.result.Head == "" && mainCheckout {
		// Preparation can fail after init and fetch but before checkout.
		// Only an absent branch qualifies. Broken refs must still fail.
		ref, err := g.line(g.directory, "symbolic-ref", "HEAD")
		if err != nil {
			return err
		}
		if _, err := g.git("show-ref", "--exists", ref); exitCode(err) != 2 {
			return errors.New("could not verify unborn checkout")
		}
		// Failed preparation must not discard ignored local files,
		// which the ordinary status check leaves out.
		files, err := g.git("ls-files", "--others")
		if err != nil {
			return err
		}
		if files != "" {
			return errors.New("worktree has local files. Remove them before cleanup")
		}
		args = []string{"rev-list"}
	}
	if mainCheckout {
		args = append(args, "--branches")
	}
	unpushed, err := g.git(append(args, "--not", "--remotes=origin")...)
	if err != nil {
		return err
	}
	if unpushed != "" {
		return errors.New("worktree has unpushed commits. Push or explicitly resolve them first")
	}
	if !mainCheckout {
		if _, err := g.run(g.repo, "", "worktree", "remove", g.directory); err != nil {
			return err
		}
		if g.result.Branch == "" {
			return nil
		}
		_, err := g.run(g.repo, "", "branch", "-D", g.result.Branch)
		return err
	}
	stashes, err := g.readStashes()
	if err != nil {
		return err
	}
	if len(stashes) > 0 {
		return errors.New("repository has saved stashes. Apply or drop them before removing it")
	}
	worktrees, err := g.run(g.repo, "", "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	if strings.Count(worktrees, "worktree ") > 1 {
		return errors.New("remove linked worktrees before the main checkout")
	}
	return g.files.RemoveAll(g.req.Root)
}

func (g *gitSession) readTracking() error {
	g.result.DefaultBranch = g.req.BaseBranch
	if g.result.Head == "" || g.req.BaseBranch == "" {
		return nil
	}
	count, err := g.line(g.directory, "rev-list", "--count", "refs/remotes/origin/"+g.req.BaseBranch+"..HEAD")
	if err != nil {
		return err
	}
	if g.result.AheadOfDefault, err = strconv.Atoi(count); err != nil {
		return err
	}
	remote, err := g.line(g.directory, "rev-parse", "--verify", "refs/remotes/origin/"+g.result.Branch)
	if err != nil || g.result.Branch == "" {
		g.result.Ahead = g.result.AheadOfDefault
		return nil
	}
	g.result.RemoteHead = remote
	counts, err := g.git("rev-list", "--left-right", "--count", "HEAD..."+remote)
	if err != nil {
		return err
	}
	_, err = fmt.Sscan(counts, &g.result.Ahead, &g.result.Behind)
	return err
}

func (g *gitSession) export() error {
	if g.result.Tree == nil || g.result.Head == "" {
		return errors.New("resolve conflicts and create a commit before exporting")
	}
	file, err := os.CreateTemp("", "agentz-export-*.bundle")
	if err != nil {
		return err
	}
	file.Close()
	os.Remove(file.Name())
	defer os.Remove(file.Name())
	// Export the staged tree through an unsigned transport commit. The trusted
	// worker constructs the actual user commit after reviewing this tree.
	commit, err := g.line(g.directory, "-c", "commit.gpgSign=false",
		"commit-tree", *g.result.Tree, "-p", g.result.Head, "-m", "Staged tree transport")
	if err != nil {
		return errors.New("could not export staged tree")
	}
	transportRef := "refs/agentz/export"
	if _, err := g.git("update-ref", transportRef, commit); err != nil {
		return err
	}
	defer g.git("update-ref", "-d", transportRef)
	if _, err := g.git("bundle", "create", file.Name(), "--branches", transportRef); err != nil {
		return err
	}
	bundle, err := os.ReadFile(file.Name())
	if err != nil {
		return err
	}
	if len(bundle) > 64<<20 {
		return errors.New("repository bundle exceeds 64 MiB")
	}
	g.result.Bundle = &bundle
	return nil
}
