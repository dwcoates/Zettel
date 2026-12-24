// The fixture's program prints what each function answers, so a test can see
// what each fault changes.
package main

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
)

type level int

const loud level = 3

type record struct {
	Name  string
	Level level
}

type logger struct{ said []string }

func (l *logger) Error(s string) { l.said = append(l.said, "error "+s) }
func (l *logger) Warn(s string)  { l.said = append(l.said, "warn "+s) }

func less(a, b int) bool { return a < b }

func both(a, b bool) bool { return a && b }

func agree(a, b bool) bool { return a && b }

func yes() bool { return true }

func asks(a bool) bool { return a && yes() }

func broken() bool { panic("broken") }

// dies panics in its right operand, whose answer no trace then sees.
func dies(a bool) (s string) {
	defer func() { s, _ = recover().(string) }()
	if a || broken() {
		return "lived"
	}
	return ""
}

type box struct {
	n    int
	held any
}

func (b *box) clone() *box { c := *b; return &c }

func (b box) same() box { return b }

// copied answers an equal box that is not the one it was given.
func copied(b *box) int {
	c := b.clone()
	c.n++
	return b.n
}

func kept(b box) int {
	c := b.same()
	return c.n
}

func either(a, b bool) bool { return a || b }

func not(a bool) bool { return !a }

func sum(a, b int) int { return a + b }

func join(a, b string) string { return a + b }

func bits(a, b uint8) uint8 { return a | b }

func rem(a, b int) int { return a % b }

func build() record { return record{Name: "n", Level: loud} }

func count() int { return 7 }

func none() int { return 0 }

func assign() string {
	s := "before"
	s = "after"
	return s
}

func fails() error { return nil }

func passes() error { return errors.New("real") }

func parsed() int {
	n, _ := strconv.Atoi("7")
	return n
}

func said() []string {
	l := &logger{}
	l.Error("lost")
	return l.said
}

func query() string { return "SELECT a FROM t WHERE b = ?" }

func early(stop bool) string {
	s := ""
	visit := func() {
		if stop {
			return
		}
		s = "went on"
	}
	visit()
	return s
}

// grow stops at once, and never once its condition is negated.
func grow() []byte {
	kept := make([]byte, 1)
	for len(kept) <= 0 {
		kept = append(kept, make([]byte, 64<<20)...)
	}
	return kept
}

func total(ns []int) int {
	sum := 1
	for _, n := range ns {
		sum += n
	}
	return sum
}

func names(m map[string]bool) int {
	n := 0
	for range m {
		n++
	}
	return n
}

func turns() string {
	left, said := 3, ""
	for left > 0 {
		left--
		said += "x"
	}
	return said
}

func trimmed(s string) string { return strings.TrimSpace(s) }

func padded() string { return " a" }

func trimmedCall() string { return strings.TrimSpace(padded()) }

func grown(ns []int) []int { return append(ns, 2) }

func message(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}

func main() {
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"less": less(1, 1), "both": both(true, false), "agree": agree(true, true), "asks": asks(true), "either": either(true, false), "not": not(true),
		"sum": sum(2, 3), "join": join("a", "b"), "bits": bits(6, 3), "rem": rem(7, 4), "build": build(),
		"count": count(), "none": none(), "assign": assign(), "fails": message(fails()), "passes": message(passes()),
		"parsed": parsed(), "said": said(), "query": query(), "early": early(true), "grow": len(grow()),
		"total": total([]int{2, 3}), "names": names(map[string]bool{"a": true, "b": true}), "turns": turns(),
		"trimmed": trimmed(" a"), "trimmedCall": trimmedCall(), "grown": grown([]int{1}),
		"dies": dies(false), "copied": copied(&box{n: 1}), "kept": kept(box{n: 1, held: []int{1}}),
	})
}
