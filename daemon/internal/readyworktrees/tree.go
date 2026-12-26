package readyworktrees

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/recordlock"
)

// The states of a ready worktree, as its state file's suffix. A TREE GOES
// THROUGH THEM IN THIS ORDER AND NEVER BACK, but for the filler's own refresh of
// a ready one (orphansIn relies on it).
//
// A TAKEN TREE'S STATE ALSO NAMES THE DIRECTORY IT IS HEADED FOR (takenFor), so
// whoever waits for that directory finds the take without opening the file: a
// descriptor closed on a file this process holds would drop its lock.
const (
	stateFilling = ".filling"
	stateReady   = ".ready"
	stateTaken   = ".taken"
)

// takenFor is the state of a tree claimed for the workspace directory DIR.
func takenFor(dir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return "." + hex.EncodeToString(sum[:8]) + stateTaken
}

// facts is what a tree's state file holds.
type facts struct {
	// Commit is what the tree is checked out at.
	Commit string `json:"commit"`
	// Settings are gitclient.CheckoutFacts.Settings as the tree was checked
	// out under.
	Settings string `json:"settings"`
	// To is the workspace directory a take is moving the tree to, written
	// before the take changes anything.
	To string `json:"to,omitempty"`
}

// tree is a ready worktree this process holds: its state file's lock is ours
// until release, forget or offer.
type tree struct {
	facts
	home  string
	id    string
	state string
	lock  *recordlock.Record
}

// dir is where the tree is kept.
func (t *tree) dir() string { return filepath.Join(t.home, t.id) }

// file is the tree's state file as it is named now.
func (t *tree) file() string { return t.dir() + t.state }

// become renames the tree's state file to STATE's. It answers fs.ErrNotExist
// when the file is no longer named what this process thought: somebody else
// changed its state first.
func (t *tree) become(state string) error {
	if err := os.Rename(t.file(), t.dir()+state); err != nil {
		return fmt.Errorf("readyworktrees: make %s %s: %w", t.file(), state, err)
	}
	t.state = state
	return nil
}

// write records the tree's facts in its state file.
func (t *tree) write() error {
	data, err := json.Marshal(t.facts)
	if err != nil {
		return fmt.Errorf("readyworktrees: encode the state of %s: %w", t.id, err)
	}
	return t.lock.Overwrite(data)
}

// read reads the tree's facts from its state file.
//
// A STATE FILE THAT DOES NOT PARSE IS A TREE NOBODY CAN VOUCH FOR (a power loss
// kept the rename and not the content, or its filling died before writing any):
// its facts stay empty, and a tree with no commit is never fit to take
// (judgeFitness) or to refresh.
func (t *tree) read() error {
	data, err := t.lock.ReadAll()
	if err != nil {
		return fmt.Errorf("readyworktrees: read %s: %w", t.file(), err)
	}
	if err := json.Unmarshal(data, &t.facts); err != nil {
		t.facts = facts{}
	}
	return nil
}

// release lets the tree's lock go, its state file standing as it is. No tree
// holds none.
func (t *tree) release() error {
	if t == nil {
		return nil
	}
	return t.lock.Release()
}

// offer makes the tree ready for anybody to take, and lets it go.
func (t *tree) offer() error { return errors.Join(t.become(stateReady), t.release()) }

// forget removes the state file of a tree that is gone from its home, and lets
// it go.
func (t *tree) forget() error {
	err := os.Remove(t.file())
	if err != nil {
		err = fmt.Errorf("readyworktrees: remove the state of %s: %w", t.id, err)
	}
	return errors.Join(err, t.release())
}

// newTree begins a tree in HOME under a new random id, holding its lock, in the
// filling state.
func newTree(home string) (*tree, error) {
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, fmt.Errorf("readyworktrees: make %s: %w", home, err)
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("readyworktrees: name a ready worktree: %w", err)
	}
	t := &tree{home: home, id: hex.EncodeToString(raw), state: stateFilling}
	lock, _, err := recordlock.TryExclusive(t.file())
	if err != nil {
		return nil, fmt.Errorf("readyworktrees: begin %s: %w", t.file(), err)
	}
	t.lock = lock
	return t, nil
}

// hold takes the lock of ID's state file, named STATE, and answers nil when the
// file is gone or somebody holds it. It never creates the file.
func hold(home, id, state string) (*tree, error) {
	lock, _, err := recordlock.TryExistingExclusive(filepath.Join(home, id) + state)
	switch {
	case errors.Is(err, recordlock.ErrWouldBlock), errors.Is(err, recordlock.ErrReplaced), errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("readyworktrees: hold %s%s: %w", id, state, err)
	}
	return &tree{home: home, id: id, state: state, lock: lock}, nil
}

// await is hold for a tree whose holder must be done first: it waits for the
// lock until CTX ends, and answers nil when the holder removed the state.
func await(ctx context.Context, home, id, state string) (*tree, error) {
	lock, err := recordlock.AwaitExisting(ctx, filepath.Join(home, id)+state)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("readyworktrees: %w", err)
	}
	return &tree{home: home, id: id, state: state, lock: lock}, nil
}

// claim makes the ready tree ID this process's, renaming its state to AS. The
// RENAME is the claim: of two processes that both saw the tree ready, one
// renames its state file and the other finds nothing to rename, and answers nil.
func claim(home, id, as string) (*tree, error) {
	t, err := hold(home, id, stateReady)
	if err != nil || t == nil {
		return nil, err
	}
	if err := t.become(as); err != nil {
		err = errors.Join(err, t.release())
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if err := t.read(); err != nil {
		return nil, errors.Join(err, t.release())
	}
	return t, nil
}

// claimAny claims one of HOME's ready trees as AS, or answers nil when none is
// ready.
func claimAny(home, as string) (*tree, error) {
	ids, err := idsIn(home, stateReady)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		t, err := claim(home, id, as)
		if err != nil || t != nil {
			return t, err
		}
	}
	return nil, nil
}

// idsIn answers the ids of HOME's trees in STATE, sorted; none when HOME does
// not exist.
func idsIn(home, state string) ([]string, error) {
	entries, err := entriesOf(home)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), state); ok && !entry.IsDir() {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// named is one tree of a home by its id and the state its file is in.
type named struct{ id, state string }

// takenIn answers HOME's taken trees, sorted, each in its own state (takenFor).
func takenIn(home string) ([]named, error) {
	names, err := idsIn(home, stateTaken)
	if err != nil {
		return nil, err
	}
	var taken []named
	for _, name := range names {
		id, _, _ := strings.Cut(name, ".")
		taken = append(taken, named{id: id, state: strings.TrimPrefix(name, id) + stateTaken})
	}
	return taken, nil
}

// entriesOf lists HOME, sorted; nothing when it does not exist.
func entriesOf(home string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("readyworktrees: list %s: %w", home, err)
	}
	return entries, nil
}

// orphansIn answers the ids of HOME's trees that NO state file names, sorted.
// A tree's state file is made before it and removed after it, so such a tree is
// what a killed git went on writing after its state was cleared.
//
// EACH STATE IS ASKED FOR AFTER THE ONE BEFORE IT, the last of them in a listing
// begun once the others were seen absent: a tree that has passed one state is
// already in the next, and never returns, so it is found in one of them.
func orphansIn(home string) ([]string, error) {
	entries, err := entriesOf(home)
	if err != nil {
		return nil, err
	}
	var unseen []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		stands := false
		for _, state := range []string{stateFilling, stateReady} {
			if _, err := os.Lstat(filepath.Join(home, entry.Name()) + state); err == nil {
				stands = true
				break
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("readyworktrees: read the state of %s: %w", entry.Name(), err)
			}
		}
		if !stands {
			unseen = append(unseen, entry.Name())
		}
	}
	if len(unseen) == 0 {
		return nil, nil
	}
	taken, err := takenIn(home)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(unseen, func(id string) bool {
		return slices.ContainsFunc(taken, func(t named) bool { return t.id == id })
	}), nil
}

// judgeFitness reads, beside its caller's own work, whether the claimed TREE
// may be given to a workspace: whole, vouched for and clean. A switch carries
// uncommitted changes and untracked files along in silence, so a tree somebody
// wrote in would hand them to a workspace that never made them. No tree is
// judged at once.
func (p *Pool) judgeFitness(ctx context.Context, t *tree) <-chan fitness {
	answer := make(chan fitness, 1)
	if t == nil {
		answer <- fitness{}
		return answer
	}
	inflight.Go(func() {
		if t.Commit == "" {
			answer <- fitness{unfit: "its state file does not read"}
			return
		}
		if _, err := os.Lstat(filepath.Join(t.dir(), ".git")); errors.Is(err, fs.ErrNotExist) {
			answer <- fitness{unfit: "its tree is gone"}
			return
		} else if err != nil {
			answer <- fitness{err: fmt.Errorf("readyworktrees: read %s: %w", t.dir(), err)}
			return
		}
		untouched, err := p.deps.Git.ReadyWorktreeUntouched(ctx, t.dir())
		switch {
		case err != nil:
			answer <- fitness{err: err}
		case !untouched:
			answer <- fitness{unfit: "somebody changed or added files in it"}
		default:
			answer <- fitness{}
		}
	})
	return answer
}
