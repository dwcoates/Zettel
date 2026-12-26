package fakegit

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file answers the git commands of a rebase worked out in the object
// database (gitclient.ReplayCommits, gitclient.MoveToReplay): the commits and
// their attributes read, the trees merged, the new commits stored, and the
// branch moved once.

// Given is what one invocation is handed beyond its arguments.
type Given struct {
	// Stdin is its whole standard input, read only for a command ReadsStdin
	// names.
	Stdin string
	// SequenceEditor is its GIT_SEQUENCE_EDITOR.
	SequenceEditor string
}

// ReadsStdin reports whether the command ARGS names takes its subjects from
// standard input. Any other command's input is left alone: a caller may never
// close it.
func ReadsStdin(args []string) bool {
	_, subject := splitGlobalOptions("", args)
	return contains(subject, "--stdin") || contains(subject, "--stdin-paths") || contains(subject, "--batch")
}

// MergedTree is what a tree made by `merge-tree --stdin` holds.
type MergedTree struct {
	// Commit is the last commit replayed into it.
	Commit string `json:"commit"`
	// Place is how many commits were replayed into it, counted from the tree
	// the replay began at.
	Place int `json:"place"`
}

// unmodeled refuses a form of a command the fake does not answer.
func unmodeled(form string) Result {
	return Result{Stderr: "fatal: fakegit: only `" + form + "` is modeled\n", Exit: 128}
}

// inputLines are the lines of STDIN, without the newline that ends the last.
func inputLines(stdin string) []string {
	if stdin == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(stdin, "\n"), "\n")
}

// catFile answers `cat-file --batch`: each commit asked for as git stores it,
// and `<asked> missing` for one that is not there.
func catFile(s *State, repo *Repo, wt *Worktree, subject []string, stdin string) Result {
	if !slices.Equal(subject, []string{"cat-file", "--batch"}) {
		return unmodeled("cat-file --batch")
	}
	var out strings.Builder
	for _, asked := range inputLines(stdin) {
		sha, ok := s.resolve(repo, wt, strings.TrimSuffix(asked, "^{commit}"))
		commit := s.Commits[sha]
		if !ok || commit == nil {
			out.WriteString(asked + " missing\n")
			continue
		}
		body := commit.stored()
		fmt.Fprintf(&out, "%s commit %d\n%s\n", sha, len(body), body)
	}
	return Result{Stdout: out.String()}
}

// stored is the commit's object: its headers, a blank line and its message.
// The fixture keeps one time, which stands for the author's and the
// committer's alike.
func (c *Commit) stored() string {
	var b strings.Builder
	b.WriteString("tree " + c.TreeOf() + "\n")
	for _, parent := range c.Parents {
		b.WriteString("parent " + parent + "\n")
	}
	at := epoch(c.AtRFC) + " +0000"
	name, email := c.committer()
	b.WriteString("author " + c.Author + " <" + c.authorEmail() + "> " + at + "\n")
	b.WriteString("committer " + name + " <" + email + "> " + at + "\n")
	b.WriteString("\n" + c.Subject + "\n")
	return b.String()
}

// diffTree answers `diff-tree --stdin -r --name-only -- <pathspec>` for the one
// pathspec the daemon asks about, the .gitattributes files: for each line, a
// commit or two trees, its ids and the paths of that name it changes, and
// nothing when it changes none.
func diffTree(s *State, subject []string, stdin string) Result {
	const attributes = ".gitattributes"
	if !slices.Equal(subject, []string{"diff-tree", "--stdin", "-r", "--name-only", "--", ":(glob,icase)**/" + attributes}) {
		return unmodeled("diff-tree --stdin -r --name-only -- :(glob,icase)**/" + attributes)
	}
	var out strings.Builder
	for _, line := range inputLines(stdin) {
		var changed []*Commit
		if one, two, trees := strings.Cut(line, " "); trees {
			changed = s.onOneSide(one, two)
		} else {
			commit := s.Commits[line]
			if commit == nil {
				return Result{Stderr: "fatal: bad object " + line + "\n", Exit: 128}
			}
			changed = []*Commit{commit}
		}
		var paths []string
		for _, commit := range changed {
			for _, changedPath := range commit.Paths {
				if strings.EqualFold(path.Base(changedPath), attributes) && !slices.Contains(paths, changedPath) {
					paths = append(paths, changedPath)
				}
			}
		}
		if len(paths) == 0 {
			continue
		}
		slices.Sort(paths)
		out.WriteString(line + "\n" + strings.Join(paths, "\n") + "\n")
	}
	return Result{Stdout: out.String()}
}

// onOneSide is every commit in the history of just one of two trees.
func (s *State) onOneSide(one, two string) []*Commit {
	first, second := s.historyOfTree(one, nil), s.historyOfTree(two, nil)
	var out []*Commit
	for sha, commit := range s.Commits {
		if first[sha] != second[sha] {
			out = append(out, commit)
		}
	}
	return out
}

// historyOfTree is every commit reachable from a commit that records TREE,
// among the commits of WITHIN when it is given.
func (s *State) historyOfTree(tree string, within map[string]bool) map[string]bool {
	reached := map[string]bool{}
	for sha, commit := range s.Commits {
		if commit.TreeOf() != tree || within != nil && !within[sha] {
			continue
		}
		for ancestor := range s.reachable(sha) {
			reached[ancestor] = true
		}
	}
	return reached
}

// mergeTrees answers `merge-tree --write-tree --stdin --no-messages
// --name-only`: for each `<base tree> -- <tree> <commit>`, the tree that
// brings into the second whatever the commit's history adds to the first.
//
// A TREE IS NAMED BY WHAT WAS REPLAYED INTO IT, in order, so one reached by
// several merges is the tree reached by a single merge bringing the same
// commits, as it is in git for changes that do not meet.
//
// A scripted rebase conflict (Conflict.RebaseCommit) conflicts here too, while
// it has not stopped a rebase in the worktree: this leaves it unmet, so the
// rebase git is then asked for meets it.
func mergeTrees(s *State, repo *Repo, wt *Worktree, subject []string, stdin string) Result {
	if !slices.Equal(subject, []string{"merge-tree", "--write-tree", "--stdin", "--no-messages", "--name-only"}) {
		return unmodeled("merge-tree --write-tree --stdin --no-messages --name-only")
	}
	var out strings.Builder
	for _, line := range inputLines(stdin) {
		base, merged, separated := strings.Cut(line, " -- ")
		tree, sha, both := strings.Cut(merged, " ")
		if !separated || !both || s.Commits[sha] == nil {
			return Result{Stderr: "fatal: malformed input line: '" + line + "'.\n", Exit: 128}
		}
		brought, ok := s.broughtBy(base, sha)
		if !ok {
			return Result{Stderr: "fatal: fakegit: no ancestor of " + sha + " records the tree " + base + "\n", Exit: 128}
		}
		// A tree some earlier commit of this same history was replayed into
		// continues its count; any other is where the count begins.
		place := 0
		if held := s.Merged[tree]; held != nil && s.reachable(sha)[held.Commit] {
			place = held.Place
		}
		var conflicted []string
		for _, commit := range brought {
			place++
			if c := s.rebaseConflict(repo, wt, place); c != nil {
				conflicted = append(conflicted, c.Paths...)
			}
			tree = replayedTree(tree, commit.SHA)
			if s.Merged == nil {
				s.Merged = map[string]*MergedTree{}
			}
			s.Merged[tree] = &MergedTree{Commit: commit.SHA, Place: place}
		}
		status := "1"
		if len(conflicted) > 0 {
			status = "0"
		}
		out.WriteString(status + "\x00" + tree + "\x00")
		for _, name := range conflicted {
			out.WriteString(name + "\x00")
		}
		out.WriteString("\x00")
	}
	return Result{Stdout: out.String()}
}

// broughtBy is every commit, merges aside, in SHA's history and not in that of
// its ancestor recording the tree BASE, oldest first. No such ancestor answers
// false.
func (s *State) broughtBy(base, sha string) ([]*Commit, bool) {
	excluded := s.historyOfTree(base, s.reachable(sha))
	if len(excluded) == 0 {
		return nil, false
	}
	var out []*Commit
	for _, commit := range s.rangeCommits(nil, ".."+sha) {
		if !excluded[commit.SHA] && len(commit.Parents) <= 1 {
			out = append(out, commit)
		}
	}
	return out, true
}

// rebaseConflict is the scripted conflict that stands at PLACE of the branch
// checked out in WT and has stopped no rebase yet, nil when there is none.
func (s *State) rebaseConflict(repo *Repo, wt *Worktree, place int) *Conflict {
	if wt == nil {
		return nil
	}
	for _, c := range s.Conflicts {
		if c.RebaseCommit == place && !c.Met && c.Branch == wt.Branch && sameRepoTree(repo, c.Dir, wt.Dir) {
			return c
		}
	}
	return nil
}

// replayedTree names the tree of COMMIT replayed onto TREE.
func replayedTree(tree, commit string) string {
	sum := sha1.Sum([]byte("replayed " + commit + " onto " + tree))
	return hex.EncodeToString(sum[:])
}

// committerIdent answers `var GIT_COMMITTER_IDENT`: the harness's identity, the
// one doing the replaying, at the time the next commit gets.
func committerIdent(s *State, subject []string) Result {
	if !slices.Equal(subject, []string{"var", "GIT_COMMITTER_IDENT"}) {
		return unmodeled("var GIT_COMMITTER_IDENT")
	}
	return Result{Stdout: fmt.Sprintf("%s <%s> %d +0000\n", HarnessName, HarnessEmail, commitTime(s.Seq+1).Unix())}
}

// hashObjects answers `hash-object -t commit -w --no-filters --stdin-paths`:
// each file named on standard input stored as the commit it holds, under the
// id git itself gives those bytes.
func hashObjects(s *State, subject []string, stdin string) Result {
	if !slices.Equal(subject, []string{"hash-object", "-t", "commit", "-w", "--no-filters", "--stdin-paths"}) {
		return unmodeled("hash-object -t commit -w --no-filters --stdin-paths")
	}
	var out strings.Builder
	for _, name := range inputLines(stdin) {
		body, err := os.ReadFile(name)
		if err != nil {
			return Result{Stderr: fmt.Sprintf("fatal: could not open '%s' for reading: %v\n", name, err), Exit: 128}
		}
		sha, err := s.storeCommit(string(body))
		if err != nil {
			return Result{Stderr: "fatal: corrupt commit: " + err.Error() + "\n", Exit: 128}
		}
		out.WriteString(sha + "\n")
	}
	return Result{Stdout: out.String()}
}

// commitID is the id git gives the commit whose object is BODY.
func commitID(body string) string {
	sum := sha1.Sum([]byte("commit " + strconv.Itoa(len(body)) + "\x00" + body))
	return hex.EncodeToString(sum[:])
}

// storeCommit adds the commit whose object is BODY to the world and answers its
// id. Storing the same bytes again answers the commit already there, as git
// does.
func (s *State) storeCommit(body string) (string, error) {
	sha := commitID(body)
	if s.Commits[sha] != nil {
		return sha, nil
	}
	headers, message, ended := strings.Cut(body, "\n\n")
	if !ended {
		return "", fmt.Errorf("it has no blank line before its message")
	}
	commit := &Commit{SHA: sha, Subject: strings.TrimSuffix(message, "\n")}
	for _, line := range strings.Split(headers, "\n") {
		key, value, _ := strings.Cut(line, " ")
		var err error
		switch key {
		case "tree":
			commit.Tree = value
		case "parent":
			if s.Commits[value] == nil {
				return "", fmt.Errorf("its parent %s is no commit", value)
			}
			commit.Parents = append(commit.Parents, value)
		case "author":
			commit.Author, commit.AuthorEmail, err = identityOf(value)
		case "committer":
			commit.Committer, commit.CommitterEmail, err = identityOf(value)
		default:
			err = fmt.Errorf("fakegit models no %q header", key)
		}
		if err != nil {
			return "", err
		}
	}
	replayed := s.Merged[commit.Tree]
	if replayed == nil || s.Commits[replayed.Commit] == nil {
		return "", fmt.Errorf("its tree %s is none a merge made", commit.Tree)
	}
	commit.Paths = s.Commits[replayed.Commit].Paths
	s.Seq++
	commit.AtRFC = commitTime(s.Seq).Format(time.RFC3339)
	s.Commits[sha] = commit
	return sha, nil
}

// identityOf reads the name and the email of `<name> <<email>> <time> <zone>`.
func identityOf(line string) (name, email string, err error) {
	name, rest, opened := strings.Cut(line, " <")
	email, _, closed := strings.Cut(rest, "> ")
	if !opened || !closed {
		return "", "", fmt.Errorf("%q is no identity", line)
	}
	return name, email, nil
}

// moveOnto answers `rebase -i --empty=drop --onto <new> <old>` for a worktree
// whose head is OLD: a rebase with nothing to replay, which moves the branch to
// NEW. It refuses what git refuses, before anything moves: a rebase already
// standing, uncommitted changes, and an editor that fails, which is what the
// daemon's own does when the branch has left OLD.
func moveOnto(s *State, repo *Repo, wt *Worktree, subject []string, editor string) Result {
	if len(subject) != 6 || !slices.Equal(subject[:4], []string{"rebase", "-i", "--empty=drop", "--onto"}) {
		return unmodeled("rebase -i --empty=drop --onto <new> <old>")
	}
	if wt == nil {
		return Result{Stderr: "fatal: not a working tree\n", Exit: 128}
	}
	onto, ok := s.resolve(repo, wt, subject[4])
	if !ok || s.Commits[onto] == nil {
		return Result{Stderr: "fatal: Does not point to a valid commit '" + subject[4] + "'\n", Exit: 128}
	}
	switch {
	case !strings.Contains(editor, subject[5]):
		return Result{Stderr: "fatal: fakegit: a move onto a replay needs a sequence editor that names the commit it starts at\n", Exit: 128}
	case wt.Rebase != nil:
		return Result{Stderr: "fatal: It seems that there is already a rebase-merge directory\n", Exit: 128}
	case wt.Dirty:
		return Result{Stderr: "error: cannot rebase: You have unstaged changes.\nerror: Please commit or stash them.\n", Exit: 1}
	case wt.Head != subject[5]:
		return Result{Stderr: "error: there was a problem with the editor '" + editor + "'\n", Exit: 1}
	}
	if wt.Branch != "" {
		repo.BranchHeads[wt.Branch] = onto
	}
	wt.Head = onto
	return Result{Stdout: "Successfully rebased and updated refs/heads/" + wt.Branch + ".\n"}
}
