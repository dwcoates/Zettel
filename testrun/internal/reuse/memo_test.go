package reuse

import (
	"errors"
	"sync"
	"testing"
)

func TestAMemoReadsAKeyOnce(t *testing.T) {
	// Arrange
	m := newMemo[string, int]()
	reads := 0
	read := func() (int, error) { reads++; return reads, nil }

	// Act
	first, err := m.get("a", read)
	again, err2 := m.get("a", read)
	other, err3 := m.get("b", read)

	// Assert
	if err := errors.Join(err, err2, err3); err != nil {
		t.Fatal(err)
	}
	if first != 1 || again != 1 || other != 2 {
		t.Fatalf("answers = %d %d %d, want the first read's twice and another key's own", first, again, other)
	}
}

func TestAMemoNeverKeepsAFailedRead(t *testing.T) {
	// Arrange
	m := newMemo[string, int]()
	broken := errors.New("disk error")

	// Act
	_, err := m.get("a", func() (int, error) { return 7, broken })
	v, err2 := m.get("a", func() (int, error) { return 3, nil })

	// Assert
	if !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the read's own", err)
	}
	if v != 3 || err2 != nil {
		t.Fatalf("the next ask = %d, %v; want it to read again", v, err2)
	}
}

func TestAMemosConcurrentCallersShareOneRead(t *testing.T) {
	// Arrange
	m := newMemo[string, int]()
	reads := 0 // unguarded: a second read is also a race the detector sees
	entered, release := make(chan struct{}), make(chan struct{})
	got := make([]int, 8)
	errs := make([]error, len(got))
	var wg sync.WaitGroup
	ask := func(i int) {
		defer wg.Done()
		got[i], errs[i] = m.get("a", func() (int, error) {
			reads++
			close(entered)
			<-release
			return 42, nil
		})
	}

	// Act: the rest ask while the first one's read is under way.
	wg.Add(len(got))
	go ask(0)
	<-entered
	for i := 1; i < len(got); i++ {
		go ask(i)
	}
	close(release)
	wg.Wait()

	// Assert
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("%d reads, want 1", reads)
	}
	for i, v := range got {
		if v != 42 {
			t.Fatalf("caller %d got %d, want 42", i, v)
		}
	}
}
