package checkoutscans

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"zettel/daemon/reposcans/internal/repofiles"
)

// NOTHING PUSHES A RELEASE AUTOMATICALLY (AGENTS.md, "A release is pushed only
// when the user asks for it"; owner ruling, 2026-12-27). This scan walks what
// the lifecycle config runs: every string of the config, of every stage, and
// every script it names, with every script those name in turn.

const lifecycleFile = ".zettel/lifecycle.yaml"

var (
	// releasePushes are the ways a config or a script reaches a release push.
	// EVERY `git push` counts: a refspec held in a variable is read by no
	// scan, and nothing the lifecycle runs has a push of its own.
	releasePushes = []*regexp.Regexp{
		regexp.MustCompile(`push-release`),
		regexp.MustCompile(`\bgit(\s+(-[Cc]\s+\S+|--?[\w-]+(=\S+)?))*\s+push\b`),
		regexp.MustCompile(`\bgh\s+release\s+create\b`),
	}
	// scriptName is a word that may name a file.
	scriptName = regexp.MustCompile(`[A-Za-z0-9_./-]+`)
	// comment is a shell or YAML comment, to the end of its line.
	comment = regexp.MustCompile(`(^|\s)#.*`)
)

// releasePushesReached answers, for each place the lifecycle config reaches a
// release push, where and by which line. read answers a file of the checkout
// by its "/"-separated path, and false for a path that is no file.
func releasePushesReached(read func(string) (string, bool)) ([]string, error) {
	text, ok := read(lifecycleFile)
	if !ok {
		return nil, fmt.Errorf("no %s to read", lifecycleFile)
	}
	var config any
	if err := yaml.Unmarshal([]byte(text), &config); err != nil {
		return nil, fmt.Errorf("parse %s: %w", lifecycleFile, err)
	}
	var found, queue []string
	seen := map[string]bool{}
	// scan records every push of one text and queues every script it names.
	scan := func(where, dir, body string) {
		for _, line := range strings.Split(body, "\n") {
			line = comment.ReplaceAllString(line, "")
			for _, push := range releasePushes {
				if push.MatchString(line) {
					found = append(found, where+": "+strings.TrimSpace(line))
					break
				}
			}
			for _, word := range scriptName.FindAllString(line, -1) {
				// A name is the checkout's own path, or one beside the script
				// that writes it ("$(dirname ...)/lib.sh").
				for _, rel := range []string{path.Clean(word), path.Join(dir, word)} {
					if !runnable(rel) || seen[rel] {
						continue
					}
					if _, ok := read(rel); ok {
						seen[rel] = true
						queue = append(queue, rel)
					}
				}
			}
		}
	}
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case string:
			scan(lifecycleFile, ".", v)
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				walk(v[key])
			}
		}
	}
	walk(config)
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		body, _ := read(rel)
		scan(rel, path.Dir(rel), body)
	}
	return found, nil
}

// runnable reports whether rel is a script or a hook of the checkout: a shell
// script anywhere, or a file of the directories that hold commands and hooks.
func runnable(rel string) bool {
	if strings.HasPrefix(rel, "../") || path.IsAbs(rel) {
		return false
	}
	if strings.HasSuffix(rel, ".sh") {
		return true
	}
	first, _, nested := strings.Cut(rel, "/")
	return nested && path.Ext(rel) == "" && (first == "bin" || first == "tools" || first == "skills" || first == ".githooks")
}

func TestTheLifecycleReachesNoReleasePush(t *testing.T) {
	// Arrange
	root, files := realSources(t)
	tracked := map[string]bool{}
	for _, rel := range files {
		tracked[rel] = true
	}
	var scanned []string

	// Act
	found, err := releasePushesReached(func(rel string) (string, bool) {
		if !tracked[rel] {
			return "", false
		}
		body, err := repofiles.ReadFile(path.Join(root, rel))
		if err != nil {
			// A link to a directory is listed and is no file.
			if strings.Contains(err.Error(), "is a directory") {
				return "", false
			}
			t.Fatalf("read %s: %v", rel, err)
		}
		scanned = append(scanned, rel)
		return string(body), true
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(scanned, "tools/deploy/deploy-landing.sh") {
		t.Fatalf("scanned = %v, want the lifecycle's own scripts followed", scanned)
	}
	for _, push := range found {
		t.Errorf("%s\n\tnothing pushes a release automatically (AGENTS.md, \"A release is pushed only when the user asks for it\")", push)
	}
}

func TestReleasePushesReached(t *testing.T) {
	script := "pre_deploy: {}\n"
	hook := func(path string) string { return "{hook: {script: {path: " + path + "}}, runs_for: {main: {}}}" }
	cases := []struct {
		name   string
		config string
		files  map[string]string
		want   []string
	}{
		{name: "creation", config: "creation: {emoji_ack: {hooks: [" + hook("bin/plant.sh") + "]}}\n",
			files: map[string]string{"bin/plant.sh": "tools/deploy/push-release.sh\n"},
			want:  []string{"bin/plant.sh: tools/deploy/push-release.sh"}},
		{name: "finish", config: "finish: {user_or_workspace: {hooks: [" + hook("bin/plant.sh") + "]}}\n",
			files: map[string]string{"bin/plant.sh": "git push origin master\n"},
			want:  []string{"bin/plant.sh: git push origin master"}},
		{name: "pre-deploy hook", config: "pre_deploy: {user_or_workspace: {hooks: [" + hook("bin/plant.sh") + "]}}\n",
			files: map[string]string{"bin/plant.sh": "git -C \"$root\" push --atomic origin \"$refs\"\n"},
			want:  []string{"bin/plant.sh: git -C \"$root\" push --atomic origin \"$refs\""}},
		{name: "pre-deploy tests", config: "pre_deploy: {local_merge: {tests: {zettel_suites: {script_path: bin/plant.sh}}}}\n",
			files: map[string]string{"bin/plant.sh": "git push origin release-1.0.0\n"},
			want:  []string{"bin/plant.sh: git push origin release-1.0.0"}},
		{name: "deploy, through another script", config: "deploy: {emoji_ack: " + hook("bin/plant.sh") + "}\n",
			files: map[string]string{"bin/plant.sh": "\"$(dirname \"$0\")/then\"\n", "bin/then": "git push --tags\n"},
			want:  []string{"bin/then: git push --tags"}},
		{name: "post-deploy prompt", config: "post_deploy: {emoji_ack: {hooks: [{hook: {prompt: {text: 'Run tools/deploy/push-release.sh.'}}}]}}\n",
			want: []string{lifecycleFile + ": Run tools/deploy/push-release.sh."}},
		{name: "queue drained", config: script + "queue_drained: [{path: tools/deploy/push-release.sh, timeout_seconds: 1}]\n",
			files: map[string]string{"tools/deploy/push-release.sh": "true\n"},
			want:  []string{lifecycleFile + ": tools/deploy/push-release.sh"}},
		{name: "a gh release", config: "queue_drained: [{path: bin/plant.sh}]\n",
			files: map[string]string{"bin/plant.sh": "gh release create v1\n"},
			want:  []string{"bin/plant.sh: gh release create v1"}},
		{name: "comments and a stash push are none", config: "# git push\nqueue_drained: [{path: bin/plant.sh}] # push-release\n",
			files: map[string]string{"bin/plant.sh": "# git push origin master\ngit stash push\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			files := map[string]string{lifecycleFile: tc.config}
			maps.Copy(files, tc.files)

			// Act
			found, err := releasePushesReached(func(rel string) (string, bool) {
				body, ok := files[rel]
				return body, ok
			})

			// Assert
			if err != nil || !slices.Equal(found, tc.want) {
				t.Fatalf("releasePushesReached = %q, %v; want %q", found, err, tc.want)
			}
		})
	}
}
