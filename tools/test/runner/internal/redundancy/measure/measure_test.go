package measure

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestEachNamesEveryFailure(t *testing.T) {
	// Arrange: two workers fail each on its own, neither before both run.
	m, _, _ := bench(t, &binary{}, 1, 0, "TestA")
	m.Jobs = 2
	var both sync.WaitGroup
	both.Add(2)

	// Act
	err := m.Each(context.Background(), 2, "work", func(_ context.Context, i int) error {
		both.Done()
		both.Wait()
		return fmt.Errorf("worker %d broke", i)
	})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "worker 0 broke") || !strings.Contains(err.Error(), "worker 1 broke") {
		t.Fatalf("each: %v", err)
	}
}
