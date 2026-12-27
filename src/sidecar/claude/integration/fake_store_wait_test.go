package integration

import (
	"context"
	"testing"

	storev1 "zettel/proto/store/v1"

	"connectrpc.com/connect"
)

// TestAWaitOnTheFakeStoreEndsAtTheBatchItAwaits hands the fake a batch only once
// the wait has asked in vain, so what ends the wait is the batch's own signal.
func TestAWaitOnTheFakeStoreEndsAtTheBatchItAwaits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want int
	}{
		{name: "the first batch", want: 1},
		{name: "a later batch", want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			ctx, cancel := testContext(t)
			defer cancel()
			fake := startFakeStore(t)
			asked := make(chan struct{}, 16)
			ended := make(chan bool, 1)
			go func() {
				ended <- fake.awaitTaken(ctx, func() bool {
					held := fake.BatchCount() >= tc.want
					asked <- struct{}{}
					return held
				})
			}()

			// Act.
			for range tc.want {
				select {
				case <-asked:
				case <-ctx.Done():
					t.Fatalf("the wait never asked: %v", context.Cause(ctx))
				}
				if _, err := fake.WriteBatch(ctx, connect.NewRequest(&storev1.WriteBatchRequest{})); err != nil {
					t.Fatalf("WriteBatch: %v", err)
				}
			}

			// Assert.
			if !<-ended {
				t.Fatalf("the wait ended without batch %d", tc.want)
			}
		})
	}
}

// TestAWaitOnTheFakeStoreEndsWithItsContext is the failure bound: a sidecar that
// exits cancels the test's context (testContext), and no batch follows.
func TestAWaitOnTheFakeStoreEndsWithItsContext(t *testing.T) {
	t.Parallel()
	// Arrange.
	fake := startFakeStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	held := fake.awaitTaken(ctx, func() bool { return false })

	// Assert.
	if held {
		t.Fatal("a wait whose context ended answered that what it awaited held")
	}
}
